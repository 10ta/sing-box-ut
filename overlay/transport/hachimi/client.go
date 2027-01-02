package hachimi

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/quic-go"
	quicCongestion "github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/quic-go/http3"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	"github.com/sagernet/sing-box/transport/hachimi/internal/protocol"
	qtls "github.com/sagernet/sing-quic"
	"github.com/sagernet/sing-quic/hysteria"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	aTLS "github.com/sagernet/sing/common/tls"
)

const defaultHandshakeTimeout = 15 * time.Second

type ClientOptions struct {
	Context         context.Context
	Dialer          N.Dialer
	Logger          logger.Logger
	Trace           bool // every diagnostic log of this client
	ServerAddress   M.Socksaddr
	ServerPorts     []string
	HopInterval     time.Duration
	HopIntervalMax  time.Duration
	MeowPassword    string
	MeowAdaptiveMTU bool
	MeowFEC         bool
	Password        string
	TLSConfig       aTLS.Config
	QUICOptions     qtls.QUICOptions
	UDPDisabled     bool
	ChromeParrot    bool
	// hachimi: the congestion controller of every connection this client opens.
	Congestion congestion.Options
	// hachimi: measured path selection (paths.go); off unless Enabled.
	PathSelection PathSelectionOptions
	// hachimi: how many source ports a new connection shakes hands from at
	// once (handshake_ut.go), up to 4; 0 is 1.
	HandshakePorts int
	// hachimi: a second connection for the download (split_ut.go); nil: one for both.
	Download *DownloadOptions
	// hachimi: sends its lines to the server, if that takes them (report_ut.go).
	Report *Reporter
	// hachimi: where records go, with Trace (evidence_ut.go). Report sends them.
	Evidence *Reporter
	Carrier  string // for them: udp or mambo; empty: not known

	downloads bool // the client of a download connection
}

type Client struct {
	ctx             context.Context
	dialer          N.Dialer
	logger          logger.Logger
	trace           bool
	serverAddr      M.Socksaddr
	serverPorts     []uint16
	hopInterval     time.Duration
	hopIntervalMax  time.Duration
	meowPassword    string
	meowAdaptiveMTU bool
	meowFEC         bool
	fecConn         atomic.Pointer[fecClientConn] // the latest, for its counters
	fecMemory       fecMemory
	password        string
	tlsConfig       aTLS.Config
	quicConfig      *quic.Config
	udpDisabled     bool
	congestion      congestion.Options
	pathSelection   PathSelectionOptions
	handshakePorts  int
	onPathSwitch    func()  // tests
	download        *Client // opens the download connections (split_ut.go)
	report          *Reporter
	evidence        evidenceSink // nil: none

	clock func() time.Time // tests; nil: time.Now

	connAccess sync.Mutex
	conn       *clientQUICConnection
	closeIdle  atomic.Bool
	pending    *clientOffer
}

func NewClient(options ClientOptions) (*Client, error) {
	var download *Client
	if options.Download != nil {
		var err error
		download, err = newDownloadClient(options)
		if err != nil {
			return nil, err
		}
	}
	quicConfig := &quic.Config{
		DisablePathMTUDiscovery:    !(runtime.GOOS == "windows" || runtime.GOOS == "linux" || runtime.GOOS == "android" || runtime.GOOS == "darwin"),
		EnableDatagrams:            !options.UDPDisabled,
		InitialStreamReceiveWindow: hysteria.DefaultStreamReceiveWindow,
		MaxStreamReceiveWindow:     hysteria.DefaultStreamReceiveWindow,
		MaxIdleTimeout:             hysteria.DefaultMaxIdleTimeout,
		KeepAlivePeriod:            hysteria.DefaultKeepAlivePeriod,
		ChromeParrot:               options.ChromeParrot,
	}
	if options.MeowAdaptiveMTU {
		if err := validateAdaptiveMTU(options.MeowPassword, options.QUICOptions.InitialPacketSize, options.ChromeParrot); err != nil {
			return nil, err
		}
	}
	applyQUICOptions(quicConfig, options.QUICOptions) // hachimi: the connection window
	if options.PathSelection.Enabled {
		// hachimi: see plainPathConn; without DF, PMTUD would probe sizes
		// the network may fragment, so packets stay at the initial size.
		quicConfig.DisablePathMTUDiscovery = true
	}
	if len(options.TLSConfig.NextProtos()) == 0 {
		options.TLSConfig.SetNextProtos([]string{http3.NextProtoH3})
	}
	if options.MeowPassword != "" {
		configureMeow(quicConfig, &options.Congestion, options.MeowAdaptiveMTU)
		if options.MeowFEC {
			if len(options.ServerPorts) > 0 {
				return nil, E.New("meow: fec cannot be combined with server_ports yet")
			}
			configureMeowFEC(quicConfig, &options.Congestion)
		}
		if options.MeowAdaptiveMTU && len(options.ServerPorts) > 0 {
			quicConfig.DisablePathMTUDiscovery = true
		}
	}
	if err := options.PathSelection.normalize(options.ChromeParrot); err != nil {
		return nil, err
	}
	if options.PathSelection.Enabled && len(options.ServerPorts) > 0 {
		return nil, E.New("path_selection and server_ports (port hopping) cannot be used together")
	}
	if options.HandshakePorts < 0 || options.HandshakePorts > maxHandshakePorts {
		return nil, E.New("handshake_ports must be between 1 and ", maxHandshakePorts)
	}
	options.Congestion.Trace = options.Trace && options.Logger != nil
	var serverPorts []uint16
	if len(options.ServerPorts) > 0 {
		var err error
		serverPorts, err = hysteria.ParsePorts(options.ServerPorts)
		if err != nil {
			return nil, err
		}
	}
	client := &Client{
		ctx:             options.Context,
		dialer:          options.Dialer,
		logger:          options.Logger,
		trace:           options.Trace,
		serverAddr:      options.ServerAddress,
		serverPorts:     serverPorts,
		hopInterval:     options.HopInterval,
		hopIntervalMax:  options.HopIntervalMax,
		meowPassword:    options.MeowPassword,
		meowAdaptiveMTU: options.MeowAdaptiveMTU,
		meowFEC:         options.MeowFEC,
		password:        options.Password,
		tlsConfig:       options.TLSConfig,
		quicConfig:      quicConfig,
		udpDisabled:     options.UDPDisabled,
		congestion:      options.Congestion,
		pathSelection:   options.PathSelection,
		handshakePorts:  options.HandshakePorts,
		download:        download,
		report:          options.Report,
	}
	if options.Evidence != nil && options.Trace && options.Logger != nil {
		client.evidence = options.Evidence
		leg := "both"
		if options.downloads {
			leg = "down"
		} else if download != nil {
			leg = "up"
		}
		client.evidenceConfig(leg, &options)
	}
	return client, nil
}

func (c *Client) offer(ctx context.Context) (*clientQUICConnection, error) {
	c.connAccess.Lock()
	conn := c.conn
	usable, silent := c.usable(conn) // hachimi: alive_ut.go
	if usable {
		c.connAccess.Unlock()
		return conn, nil
	}
	pending := c.pending
	if pending != nil {
		c.connAccess.Unlock()
		select {
		case <-pending.done:
			return pending.conn, pending.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	// A pending offer is shared by concurrent callers. Do not derive offerCtx
	// from the foreground request ctx: a timed-out request must stop waiting for
	// the shared result, but it must not tear down the background QUIC dial that
	// may still be reused by later requests. The connection attempt is owned by
	// the client lifetime context instead.
	offerCtx := c.ctx
	if offerCtx == nil {
		offerCtx = context.Background()
	}
	offerCtx, cancel := context.WithCancelCause(offerCtx)
	pending = &clientOffer{
		done:   make(chan struct{}),
		cancel: cancel,
	}
	c.pending = pending
	c.connAccess.Unlock()

	go c.completeOffer(pending, offerCtx, silent)

	select {
	case <-pending.done:
		return pending.conn, pending.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *Client) offerWithStream(ctx context.Context) (*clientQUICConnection, error) {
	for {
		conn, err := c.offer(ctx)
		if err != nil {
			return nil, err
		}
		if conn.acquireStream() {
			return conn, nil
		}
	}
}

func (c *Client) completeOffer(pending *clientOffer, offerCtx context.Context, silent *clientQUICConnection) {
	var (
		conn *clientQUICConnection
		err  error
	)
	if silent != nil {
		conn, err = c.renew(offerCtx, silent)
	} else {
		conn, err = c.open(offerCtx)
	}
	pending.cancel(nil)

	discardErr := err
	shouldDiscard := false
	c.connAccess.Lock()
	if pending.discarded {
		shouldDiscard = true
		if pending.cause != nil {
			discardErr = pending.cause
		}
		pending.err = discardErr
	} else {
		pending.conn = conn
		pending.err = err
		c.report.works(err == nil) // hachimi: report_ut.go
		if err == nil {
			c.conn = conn
		}
	}
	if c.pending == pending {
		c.pending = nil
	}
	close(pending.done)
	c.connAccess.Unlock()

	if shouldDiscard && conn != nil {
		conn.closeWithError(discardErr)
	}
}

func (c *Client) packetCodec() quic.PacketCodec {
	if c.meowFEC {
		return nil // fecClientConn encrypts
	}
	if c.meowPassword != "" {
		return meowTransportCodec(c.meowPassword, false, c.meowAdaptiveMTU)
	}
	return nil
}

// offerNew opens one connection; split is its header (split_ut.go) or empty.
func (c *Client) offerNew(ctx context.Context, split string) (*clientQUICConnection, error) {
	if c.handshakePorts > 1 {
		return c.offerRace(ctx, split)
	}
	return c.offerOn(ctx, c.newAttempt(split), split, nil)
}

// offerOn opens one connection from one socket. With claim, it authenticates
// only if claim says so once the handshake is complete.
func (c *Client) offerOn(ctx context.Context, attempt *attempt, split string, claim func() bool) (*clientQUICConnection, error) {
	dialCtx := ctx
	hopCtx := c.ctx
	if hopCtx == nil {
		hopCtx = context.Background()
	}
	firstDial := true
	dialFunc := func(serverAddr M.Socksaddr) (net.Conn, error) {
		currentCtx := hopCtx
		if firstDial {
			// The initial socket open belongs to the shared offer. Later port hops
			// belong to the live client connection and must outlive any one caller.
			currentCtx = dialCtx
			firstDial = false
		}
		return c.openCarrier(currentCtx, serverAddr)
	}
	var (
		rawConn net.Conn
		err     error
	)
	if len(c.serverPorts) == 0 {
		rawConn, err = dialFunc(c.serverAddr)
		if err != nil {
			attempt.failed("dial", err)
			return nil, err
		}
		attempt.dialed(rawConn)
		if c.pathSelection.Enabled {
			raisePathBuffers(rawConn)
			rawConn = plainPathConn{rawConn}
		}
	} else {
		rawConn, err = hysteria.NewHopConn(dialFunc, c.serverAddr, c.serverPorts, c.hopInterval, c.hopIntervalMax)
		if err != nil {
			attempt.failed("dial", err)
			return nil, err
		}
	}
	rawConn, fecConn := c.wrapCarrier(rawConn)
	if attempt != nil && fecConn != nil {
		attempt.fec = fecConn
	}
	codec := c.packetCodec()
	conn, err := c.authenticateAndWrap(ctx, attempt, split, rawConn, func(quicConnPtr **quic.Conn) (http.RoundTripper, error) {
		// CreateTransport writes to the config; other sockets may be using it.
		transport, err := qtls.CreateTransport(rawConn, quicConnPtr, c.tlsConfig, c.quicConfig.Clone(), codec)
		if err == nil && claim != nil {
			err = admit(transport, claim)
		}
		return transport, err
	})
	if err == nil && fecConn != nil {
		c.fecConn.Store(fecConn)
	}
	return conn, err
}

func (c *Client) authenticateAndWrap(ctx context.Context, attempt *attempt, split string, rawConn io.Closer, createTransport func(quicConnPtr **quic.Conn) (http.RoundTripper, error)) (*clientQUICConnection, error) {
	var quicConn *quic.Conn
	http3Transport, err := createTransport(&quicConn)
	if err != nil {
		attempt.failed("dial", err)
		rawConn.Close()
		return nil, err
	}
	request := authRequest()
	protocol.AuthRequestToHeader(request.Header, protocol.AuthRequest{Auth: c.password}) // hachimi: Rx 0 (no Brutal)
	if split != "" {
		request.Header.Set(protocol.HeaderSplit, split)
	}
	if c.report != nil {
		request.Header.Set(protocol.HeaderLog, c.report.offer(time.Now(), attempt))
	}
	handshakeTimeout := c.tlsConfig.HandshakeTimeout()
	if handshakeTimeout <= 0 {
		handshakeTimeout = defaultHandshakeTimeout
	}
	authCtx, authCancel := context.WithTimeout(ctx, handshakeTimeout)
	defer authCancel()
	response, err := http3Transport.RoundTrip(request.WithContext(attempt.watch(authCtx)))
	if err != nil {
		attempt.failed("", err)
		// hachimi: a canceled request leaves its dial running, which still
		// sets quicConn. Close cancels the dial and waits for its end.
		if closer, ok := http3Transport.(io.Closer); ok {
			closer.Close()
			if quicConn != nil {
				quicConn.CloseWithError(0, "")
			}
		}
		rawConn.Close()
		return nil, err
	}
	response.Body.Close()
	if response.StatusCode != protocol.StatusAuthOK {
		if quicConn != nil {
			quicConn.CloseWithError(0, "")
		}
		rawConn.Close()
		err = E.New("authentication failed, status code: ", response.StatusCode)
		attempt.failed("auth", err)
		return nil, err
	}
	if split != "" && response.Header.Get(protocol.HeaderSplit) == "" {
		quicConn.CloseWithError(0, "")
		rawConn.Close()
		err = errNoSplit
		attempt.failed("auth", err)
		return nil, err
	}
	authResponse := protocol.AuthResponseFromHeader(response.Header)
	// hachimi: always our own controller; a server's Rx (Brutal) is ignored.
	cc := pathCongestion(c.congestion, M.SocksaddrFromNet(quicConn.RemoteAddr()))
	cc.Delays, cc.PathCap = delaysOf(rawConn), pathCapOf(rawConn)
	sender := congestion.NewSender(quicConn.InitialPacketSize(), cc)
	quicConn.SetCongestionControl(sender)
	attempt.opened(quicConn)
	conn := &clientQUICConnection{
		quicConn:    quicConn,
		rawConn:     rawConn,
		transport:   http3Transport,
		connDone:    make(chan struct{}),
		udpDisabled: !authResponse.UDPEnabled,
		udpConnMap:  make(map[uint32]*udpPacketConn),
		closeIdle:   &c.closeIdle,
	}
	conn.silence.look(c.now(), 0)
	if attempt != nil {
		conn.watch = newConnWatch(c.logger, quicConn, sender, c.trace, attempt.label, rawConn, nil, newConnEvidence(c.evidence, attempt.label))
	}
	if c.pathSelection.Enabled {
		conn.activity = new(pathActivity)
		conn.pathAddr.Store(&pathLocalAddr{quicConn.LocalAddr()})
		c.startPathSelection(conn, sender)
	}
	if c.report != nil && c.report.takes(response.Header.Get(protocol.HeaderLog)) {
		go c.report.serve(conn)
	}
	if !c.udpDisabled {
		go c.loopMessages(conn)
	}
	go func() {
		c.watchSilence(conn) // hachimi: until the connection has ended
		<-quicConn.Context().Done()
		if _, silent := errors.AsType[*quic.IdleTimeoutError](context.Cause(quicConn.Context())); silent {
			c.report.works(false) // hachimi: report_ut.go
		}
		conn.closeWithError(context.Cause(quicConn.Context()))
	}()
	return conn, nil
}

func (c *Client) DialConn(ctx context.Context, destination M.Socksaddr) (net.Conn, error) {
	conn, err := c.offerWithStream(ctx)
	if err != nil {
		return nil, err
	}
	stream, err := conn.quicConn.OpenStream()
	if err != nil {
		conn.releaseStream(false)
		return nil, err
	}
	receive, receiver := stream, conn
	if conn.download != nil {
		receiver = conn.download
		receive, err = receiver.quicConn.OpenStream()
		if err != nil {
			stream.CancelRead(0)
			stream.CancelWrite(0)
			conn.releaseStream(false)
			return nil, err
		}
	}
	clientStream := &clientConn{
		Stream:      stream,
		parent:      conn,
		receive:     receive,
		receiver:    receiver,
		destination: destination,
		keepSession: qtls.KeepSessionFromContext(ctx),
		wait:        streamWait{watch: conn.watch, replies: receiver.watch},
	}
	clientStream.downloadTrace = receiver.watch.beginDownloadTrace()
	clientStream.evidence = newStreamEvidence(conn.watch, receiver.watch, stream.StreamID(), false)
	clientStream.startup.init(stream, c.congestion.StreamStartup)
	clientStream.wait.register(destination)
	return clientStream, nil
}

func (c *Client) ListenPacket(ctx context.Context) (net.PacketConn, error) {
	if c.udpDisabled {
		return nil, os.ErrInvalid
	}
	conn, err := c.offer(ctx)
	if err != nil {
		return nil, err
	}
	if conn.udpDisabled {
		return nil, E.New("UDP disabled by server")
	}
	var sessionID uint32
	clientPacketConn := newUDPPacketConn(c.ctx, conn.quicConn, func() {
		conn.releaseUDPSession(sessionID)
	})
	if c.pathSelection.Enabled {
		clientPacketConn.pathAddr = &conn.pathAddr
		clientPacketConn.activity = conn.activity
	}
	conn.access.Lock()
	select {
	case <-conn.connDone:
		conn.access.Unlock()
		return nil, E.Errors(conn.connErr, os.ErrClosed)
	default:
	}
	sessionID = conn.udpSessionID
	conn.udpSessionID++
	conn.opened++
	conn.watch.evidenceUDP()
	conn.udpConnMap[sessionID] = clientPacketConn
	conn.access.Unlock()
	clientPacketConn.sessionID = sessionID
	return clientPacketConn, nil
}

func (c *Client) CloseWithError(err error) error {
	c.connAccess.Lock()
	conn := c.conn
	c.conn = nil
	pending := c.pending
	if pending != nil {
		pending.discarded = true
		pending.cause = err
	}
	c.connAccess.Unlock()

	if pending != nil {
		pending.cancel(err)
	}
	if conn != nil {
		conn.closeWithError(err)
	}
	return nil
}

func (c *Client) SetKeepIdleConnections(keep bool) {
	c.closeIdle.Store(!keep)
	if !keep {
		c.CloseIdleConnections()
	}
}

func (c *Client) CloseIdleConnections() {
	c.connAccess.Lock()
	conn := c.conn
	c.connAccess.Unlock()
	if conn == nil {
		return
	}
	conn.access.Lock()
	closed := conn.streams == 0 && len(conn.udpConnMap) == 0 && conn.markClosedLocked(os.ErrClosed)
	conn.access.Unlock()
	if closed {
		conn.closeTransport()
	}
}

type clientOffer struct {
	done      chan struct{}
	cancel    func(error)
	conn      *clientQUICConnection
	err       error
	discarded bool
	cause     error
}

type clientQUICConnection struct {
	quicConn     *quic.Conn
	rawConn      io.Closer
	transport    http.RoundTripper // asks whether the server is there (alive_ut.go)
	silence      silence
	connDone     chan struct{}
	connErr      error
	udpDisabled  bool
	access       sync.RWMutex
	udpConnMap   map[uint32]*udpPacketConn
	udpSessionID uint32
	streams      int
	opened       uint64 // streams and UDP sessions so far
	closeIdle    *atomic.Bool
	pathAddr     atomic.Pointer[pathLocalAddr]
	activity     *pathActivity
	watch        *connWatch // stall log (stall.go); nil without a logger

	// Of a pair (split_ut.go): the upload connection has download, the
	// download connection has upload.
	download *clientQUICConnection
	upload   atomic.Pointer[clientQUICConnection]
}

func (c *clientQUICConnection) active() bool {
	select {
	case <-c.quicConn.Context().Done():
		return false
	default:
	}
	select {
	case <-c.connDone:
		return false
	default:
	}
	return c.download == nil || c.download.active()
}

func (c *clientQUICConnection) acquireStream() bool {
	c.access.Lock()
	defer c.access.Unlock()
	select {
	case <-c.connDone:
		return false
	default:
	}
	c.streams++
	c.opened++
	return true
}

func (c *clientQUICConnection) releaseStream(keepSession bool) {
	c.access.Lock()
	c.streams--
	c.quieted()
	closed := c.closeIdle.Load() && !keepSession && c.streams == 0 && len(c.udpConnMap) == 0 && c.markClosedLocked(os.ErrClosed)
	c.access.Unlock()
	if closed {
		c.closeTransport()
	}
}

func (c *clientQUICConnection) releaseUDPSession(sessionID uint32) {
	c.access.Lock()
	delete(c.udpConnMap, sessionID)
	c.quieted()
	closed := c.closeIdle.Load() && c.streams == 0 && len(c.udpConnMap) == 0 && c.markClosedLocked(os.ErrClosed)
	c.access.Unlock()
	if closed {
		c.closeTransport()
	}
}

func (c *clientQUICConnection) markClosedLocked(err error) bool {
	select {
	case <-c.connDone:
		return false
	default:
	}
	c.connErr = err
	c.watch.closing(err)
	close(c.connDone)
	return true
}

func (c *clientQUICConnection) closeWithError(err error) {
	c.access.Lock()
	if !c.markClosedLocked(err) {
		c.access.Unlock()
		return
	}
	udpConnMap := c.udpConnMap
	c.udpConnMap = make(map[uint32]*udpPacketConn)
	c.access.Unlock()
	for _, udpConn := range udpConnMap {
		udpConn.closeWithError(err)
	}
	c.closeTransport()
}

func (c *clientQUICConnection) closeTransport() {
	_ = c.quicConn.CloseWithError(0, "")
	_ = c.rawConn.Close()
}

type clientConn struct {
	*quic.Stream
	parent         *clientQUICConnection
	receive        *quic.Stream          // Stream, or that of the download connection
	receiver       *clientQUICConnection // parent, or the download connection
	destination    M.Socksaddr
	keepSession    bool
	writeAccess    sync.Mutex
	startup        streamStartup
	requestWritten atomic.Bool
	// guarded by writeAccess
	downloadRequested bool
	responseRead      bool
	closeOnce         sync.Once
	wait              streamWait // stall log (stall.go)
	downloadTrace     *fecDownloadTrace
	evidence          *streamEvidence
}

func (c *clientConn) NeedHandshake() bool {
	return !c.requestWritten.Load()
}

func (c *clientConn) Read(p []byte) (n int, err error) {
	if !c.responseRead {
		status, errorMessage, err := protocol.ReadTCPResponse(c.receive)
		if err != nil {
			c.evidence.readError(err)
			return 0, qtls.WrapError(err)
		}
		c.wait.replied(c.destination, status, errorMessage)
		c.evidence.replied()
		if !status {
			c.evidence.ended("refused")
			return 0, E.New("remote error: ", errorMessage)
		}
		c.responseRead = true
	}
	n, err = c.receive.Read(p)
	c.evidence.moveDown(n)
	c.evidence.readError(err)
	if n > 0 {
		c.receiver.activity.mark()
		if d := c.downloadTrace; d != nil {
			d.read.Add(uint64(n))
		}
		c.wait.received(c.destination)
	}
	return n, wrapDownloadError(err)
}

func (c *clientConn) Write(p []byte) (n int, err error) {
	// quic-go serializes writes inside the stream. Include the first request
	// header and timing in that ordering when callers write concurrently.
	c.writeAccess.Lock()
	defer c.writeAccess.Unlock()
	if c.wait.watch != nil {
		c.wait.beginWrite(time.Now())
		defer func() { c.wait.endWrite(c.destination, n, len(p), err) }()
	}
	if !c.requestWritten.Load() {
		if err = c.requestDownload(); err != nil {
			return 0, qtls.WrapError(err)
		}
		buffer := protocol.WriteTCPRequest(c.destination.String(), p)
		defer buffer.Release()
		_, err = c.writeStream(buffer.Bytes())
		if err != nil {
			return 0, qtls.WrapError(err)
		}
		c.requestWritten.Store(true)
		c.evidence.moveUp(len(p))
		return len(p), nil
	}
	n, err = c.writeStream(p)
	c.evidence.moveUp(n)
	return n, qtls.WrapError(err)
}

// A single large Write can span many probe rounds. Observe new STREAM bytes
// as QUIC admits them, not time spent blocked waiting for flow control.
// Keep the small-write buffering fast path (a non-nil limiter disables it).
func (c *clientConn) writeStream(p []byte) (int, error) {
	if ahead := c.startup.ahead(len(p)); ahead > 0 {
		n, err := c.writeStream(p[:ahead])
		if err != nil {
			return n, err
		}
		rest, err := c.writeStream(p[ahead:])
		return n + rest, err
	}
	c.startup.beforeWrite(c.Stream, len(p))
	c.parent.watch.writing(+1)
	defer c.parent.watch.writing(-1)
	a := c.parent.activity
	if a != nil && len(p) > int(quicCongestion.MaxPacketBufferSize) {
		return c.Stream.WriteWithLimit(p, a.admit)
	}
	n, err := c.Stream.Write(p)
	if n > 0 {
		a.mark()
	}
	return n, err
}

func (a *pathActivity) admit(n int) int {
	if n > 0 {
		a.mark()
	}
	return n
}

func (c *clientConn) LocalAddr() net.Addr {
	return M.Socksaddr{}
}

func (c *clientConn) RemoteAddr() net.Addr {
	return M.Socksaddr{}
}

func (c *clientConn) Close() error {
	c.wait.closed(c.destination)
	c.evidence.close()
	c.Stream.CancelRead(0)
	err := c.Stream.Close()
	// quic-go's Stream.Close does not unblock a Write blocked on flow control,
	// but a past write deadline does; buffered data and the FIN are unaffected.
	c.Stream.SetWriteDeadline(time.Now())
	if c.receive != c.Stream {
		c.receive.CancelRead(0)
		c.receive.Close()
	}
	c.closeOnce.Do(func() {
		if d := c.downloadTrace; d != nil {
			w := c.receiver.watch
			if line := d.line(w.fecPath.Load(), time.Now()); line != "" {
				w.logger.Info("trace: ", line, "; ", w.label)
			}
		}
		c.wait.unregister()
		c.parent.releaseStream(c.keepSession)
	})
	return err
}
