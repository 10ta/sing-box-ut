package hachimi

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/quic-go/http3"
	"github.com/sagernet/quic-go/quicvarint"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	"github.com/sagernet/sing-box/transport/hachimi/internal/protocol"
	qtls "github.com/sagernet/sing-quic"
	"github.com/sagernet/sing-quic/hysteria"
	"github.com/sagernet/sing/common"
	"github.com/sagernet/sing/common/auth"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	aTLS "github.com/sagernet/sing/common/tls"
)

type ServiceOptions struct {
	Context           context.Context
	Logger            logger.Logger
	Trace             bool // every diagnostic log of this service
	MeowPassword      string
	MeowAdaptiveMTU   bool
	MeowFEC           bool
	TLSConfig         aTLS.ServerConfig
	QUICOptions       qtls.QUICOptions
	UDPDisabled       bool
	UDPTimeout        time.Duration
	Handler           ServerHandler
	MasqueradeHandler http.Handler
	// hachimi: the congestion controller of every connection the service accepts.
	Congestion congestion.Options
	// hachimi: log what clients report (report_ut.go).
	TakeLogs bool
	// hachimi: where records go, with Trace (evidence_ut.go).
	Evidence *Evidence
}

type ServerHandler interface {
	N.TCPConnectionHandlerEx
	N.UDPConnectionHandlerEx
}

type Service[U comparable] struct {
	ctx               context.Context
	logger            logger.Logger
	trace             bool
	meowPassword      string
	meowAdaptiveMTU   bool
	meowFEC           bool
	fecConn           *fecServerConn
	tlsConfig         aTLS.ServerConfig
	quicConfig        *quic.Config
	userMap           map[string]U
	udpDisabled       bool
	udpTimeout        time.Duration
	handler           ServerHandler
	masqueradeHandler http.Handler
	quicListener      io.Closer
	congestion        congestion.Options
	takeLogs          bool
	speeds            congestion.PathSpeeds
	reportPace        reportPace
	evidence          *Evidence
}

func NewService[U comparable](options ServiceOptions) (*Service[U], error) {
	quicConfig := &quic.Config{
		DisablePathMTUDiscovery:    !(runtime.GOOS == "windows" || runtime.GOOS == "linux" || runtime.GOOS == "android" || runtime.GOOS == "darwin"),
		EnableDatagrams:            !options.UDPDisabled,
		MaxIncomingStreams:         1 << 60,
		InitialStreamReceiveWindow: hysteria.DefaultStreamReceiveWindow,
		MaxStreamReceiveWindow:     hysteria.DefaultStreamReceiveWindow,
		MaxIdleTimeout:             hysteria.DefaultMaxIdleTimeout,
		KeepAlivePeriod:            hysteria.DefaultKeepAlivePeriod,
		DisablePathManager:         true,
	}
	if options.MeowAdaptiveMTU {
		if err := validateAdaptiveMTU(options.MeowPassword, options.QUICOptions.InitialPacketSize, false); err != nil {
			return nil, err
		}
	}
	applyQUICOptions(quicConfig, options.QUICOptions) // hachimi: the connection window
	if options.MasqueradeHandler == nil {
		options.MasqueradeHandler = http.NotFoundHandler()
	}
	if len(options.TLSConfig.NextProtos()) == 0 {
		options.TLSConfig.SetNextProtos([]string{http3.NextProtoH3})
	}
	if options.MeowPassword != "" {
		configureMeow(quicConfig, &options.Congestion, options.MeowAdaptiveMTU)
		if options.MeowFEC {
			configureMeowFEC(quicConfig, &options.Congestion)
		}
	}
	options.Congestion.Trace = options.Trace && options.Logger != nil
	return &Service[U]{
		ctx:               options.Context,
		logger:            options.Logger,
		trace:             options.Trace,
		meowPassword:      options.MeowPassword,
		meowAdaptiveMTU:   options.MeowAdaptiveMTU,
		meowFEC:           options.MeowFEC,
		tlsConfig:         options.TLSConfig,
		quicConfig:        quicConfig,
		userMap:           make(map[string]U),
		udpDisabled:       options.UDPDisabled,
		udpTimeout:        options.UDPTimeout,
		handler:           options.Handler,
		masqueradeHandler: options.MasqueradeHandler,
		congestion:        options.Congestion,
		takeLogs:          options.TakeLogs,
		evidence:          options.Evidence,
	}, nil
}

func (s *Service[U]) UpdateUsers(userList []U, passwordList []string) {
	userMap := make(map[string]U)
	for i, user := range userList {
		userMap[passwordList[i]] = user
	}
	s.userMap = userMap
}

func (s *Service[U]) Start(conn net.PacketConn) error {
	err := qtls.ConfigureHTTP3(s.tlsConfig)
	if err != nil {
		return err
	}
	var options qtls.ListenOptions
	if s.meowFEC {
		s.fecConn = newFECServerConn(conn, s.meowPassword, s.trace)
		s.fecConn.limiter = s.congestion.Limiter
		conn = s.fecConn
		options.DisableVersionNegotiationPackets = true
	} else if s.meowPassword != "" {
		options.PacketCodec = meowTransportCodec(s.meowPassword, true, s.meowAdaptiveMTU)
	}
	options.DisableVersionNegotiationPackets = options.DisableVersionNegotiationPackets || options.PacketCodec != nil
	options.StatelessReset = options.PacketCodec == nil && !s.meowFEC
	listener, err := qtls.Listen(conn, s.tlsConfig, s.quicConfig, options)
	if err != nil {
		return err
	}
	s.quicListener = listener
	go s.loopConnections(listener)
	return nil
}

func (s *Service[U]) Close() error {
	return common.Close(s.quicListener)
}

func (s *Service[U]) loopConnections(listener qtls.Listener) {
	for {
		connection, err := listener.Accept(s.ctx)
		if err != nil {
			if E.IsClosedOrCanceled(err) || errors.Is(err, quic.ErrServerClosed) {
				s.logger.Debug(E.Cause(err, "listener closed"))
			} else {
				s.logger.Error(E.Cause(err, "listener closed"))
			}
			return
		}
		go s.handleConnection(connection)
	}
}

func (s *Service[U]) handleConnection(connection *quic.Conn) {
	session := &serverSession[U]{
		Service:    s,
		ctx:        s.ctx,
		quicConn:   connection,
		connDone:   make(chan struct{}),
		accepted:   time.Now(),
		udpConnMap: make(map[uint32]*udpPacketConn),
	}
	httpServer := http3.Server{
		Handler:          session,
		StreamDispatcher: session.dispatchStream,
	}
	_ = httpServer.ServeQUICConn(connection)
	_ = connection.CloseWithError(0, "")
}

type serverSession[U comparable] struct {
	*Service[U]
	ctx           context.Context
	quicConn      *quic.Conn
	connAccess    sync.Mutex
	connDone      chan struct{}
	connErr       error
	authenticated bool
	authUser      U
	udpAccess     sync.RWMutex
	udpConnMap    map[uint32]*udpPacketConn

	// One connection of a pair (split_ut.go); nil: both directions here.
	split          *serverSplit
	splitDirection string

	accepted time.Time
	watch    *connWatch // nil without hachimi_trace

	clientLog atomic.Pointer[clientLog] // nil: the client sends none (report_ut.go)
}

func (s *serverSession[U]) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && r.Host == protocol.URLHost && r.URL.Path == protocol.URLPath {
		if s.authenticated {
			protocol.AuthResponseToHeader(w.Header(), protocol.AuthResponse{
				UDPEnabled: !s.udpDisabled,
				RxAuto:     true,
			})
			w.WriteHeader(protocol.StatusAuthOK)
			return
		}
		request := protocol.AuthRequestFromHeader(r.Header)
		user, loaded := s.userMap[request.Auth]
		if !loaded {
			if s.trace && s.logger != nil {
				s.logger.Info("event: fail peer=", s.quicConn.RemoteAddr(), " stage=auth reason=\"unknown password\"")
			}
			s.masqueradeHandler.ServeHTTP(w, r)
			return
		}
		s.authUser = user
		header := r.Header.Get(protocol.HeaderSplit)
		if header != "" {
			s.joinSplit(request.Auth, header, w.Header())
		}
		s.authenticated = true
		// hachimi: always our own controller; a client's Rx (Brutal) is ignored.
		cc := pathCongestion(s.congestion, M.SocksaddrFromNet(s.quicConn.RemoteAddr()))
		cc.Delays, cc.PathCap = s.delays(), s.pathCap()
		cc.Speed = s.speeds.Of(speedPlace[U]{user, placeOf(s.quicConn.RemoteAddr())})
		cc.PathLoss = s.pathLoss(cc.Speed)
		sender := congestion.NewSender(s.quicConn.InitialPacketSize(), cc)
		s.quicConn.SetCongestionControl(sender)
		if s.split == nil {
			header = "" // refused, or not asked for
		}
		s.openWatch(header, sender)
		if offer, ok := strings.CutSuffix(r.Header.Get(protocol.HeaderLog), " "+evidenceOffer); ok {
			s.acceptEvidence(offer, request.Auth, w.Header())
		} else if offer != "" {
			s.acceptLog(offer, w.Header())
		}
		protocol.AuthResponseToHeader(w.Header(), protocol.AuthResponse{
			UDPEnabled: !s.udpDisabled,
			RxAuto:     true,
		})
		w.WriteHeader(protocol.StatusAuthOK)
		if s.ctx.Done() != nil {
			go func() {
				select {
				case <-s.ctx.Done():
					s.closeWithError(s.ctx.Err())
				case <-s.connDone:
				}
			}()
		}
		if !s.udpDisabled {
			go s.loopMessages()
		}
	} else if log := s.clientLog.Load(); log != nil && r.Method == http.MethodPost && r.Host == protocol.URLHost && r.URL.Path == protocol.URLPathLog {
		log.ServeHTTP(w, r)
	} else {
		s.masqueradeHandler.ServeHTTP(w, r)
	}
}

func (s *serverSession[U]) dispatchStream(frameType http3.FrameType, stream *quic.Stream, err error) (bool, error) {
	if !s.authenticated || err != nil {
		return false, nil
	}
	expected, handle := http3.FrameType(protocol.FrameTypeTCPRequest), s.handleStream
	if s.splitDirection == splitDownload {
		expected, handle = protocol.FrameTypeDownloadRequest, s.handleDownloadStream
	}
	if frameType != expected {
		return false, nil
	}
	_, err = quicvarint.Read(quicvarint.NewReader(stream))
	if err != nil {
		s.logger.Error(E.Cause(err, "seek frame type"))
		return true, nil
	}
	go func() {
		hErr := handle(stream)
		if hErr != nil {
			stream.CancelRead(0)
			stream.Close()
			s.logger.Error(E.Cause(hErr, "handle stream request"))
		}
	}()
	return true, nil
}

func (s *serverSession[U]) handleStream(stream *quic.Stream) error {
	destinationString, err := protocol.ReadTCPRequest(stream)
	if err != nil {
		return E.New("read TCP request")
	}
	destination := M.ParseSocksaddr(destinationString).Unwrap()
	if len(destination.Fqdn) > 255 {
		return E.New("fqdn too long")
	}
	var conn net.Conn
	if s.split != nil {
		stream.Close() // the response goes the other way
		start := time.Now()
		half, err := s.split.fetch(uint64(stream.StreamID()))
		if err != nil {
			return err
		}
		s.watch.paired(time.Since(start), "after the request for %s its download stream came", destination)
		pair := &splitServerConn{serverConn: serverConn{Stream: half.stream, quicConn: half.quicConn, watch: half.watch}, upload: stream}
		pair.startup.init(half.stream, half.startup)
		pair.target = s.watch.target(destination)
		pair.evidence = newStreamEvidence(s.watch, half.watch, stream.StreamID(), true)
		conn = pair
	} else {
		single := &serverConn{Stream: stream, quicConn: s.quicConn, watch: s.watch}
		single.startup.init(stream, s.congestion.StreamStartup)
		single.target = s.watch.target(destination)
		single.evidence = newStreamEvidence(s.watch, s.watch, stream.StreamID(), true)
		conn = single
	}
	s.handler.NewConnectionEx(auth.ContextWithUser(s.ctx, s.authUser), conn, M.SocksaddrFromNet(s.quicConn.RemoteAddr()).Unwrap(), destination, nil)
	return nil
}

func (s *serverSession[U]) closeWithError(err error) {
	s.connAccess.Lock()
	defer s.connAccess.Unlock()
	select {
	case <-s.connDone:
		return
	default:
		s.connErr = err
		s.watch.closing(err)
		close(s.connDone)
	}
	if E.IsClosedOrCanceled(err) {
		s.logger.Debug(E.Cause(err, "connection failed"))
	} else {
		s.logger.Error(E.Cause(err, "connection failed"))
	}
	s.udpAccess.Lock()
	udpConnMap := s.udpConnMap
	s.udpConnMap = make(map[uint32]*udpPacketConn)
	s.udpAccess.Unlock()
	for _, udpConn := range udpConnMap {
		udpConn.closeWithError(err)
	}
	_ = s.quicConn.CloseWithError(0, "")
}

type serverConn struct {
	*quic.Stream
	quicConn        *quic.Conn  // of Stream
	interrupted     atomic.Bool // interrupt_ut.go
	writeAccess     sync.Mutex
	startup         streamStartup
	responseWritten bool
	target          *targetWait // stall log (event_ut.go)
	watch           *connWatch  // of the connection it writes to
	evidence        *streamEvidence
}

func (c *serverConn) HandshakeFailure(err error) error {
	c.writeAccess.Lock()
	defer c.writeAccess.Unlock()
	if c.responseWritten {
		return os.ErrInvalid
	}
	c.responseWritten = true
	c.evidence.ended("refused")
	buffer := protocol.WriteTCPResponse(false, err.Error(), nil)
	defer buffer.Release()
	return common.Error(c.writeStream(buffer.Bytes()))
}

func (c *serverConn) HandshakeSuccess() error {
	c.target.connected()
	c.evidence.replied()
	c.writeAccess.Lock()
	defer c.writeAccess.Unlock()
	if c.responseWritten {
		return nil
	}
	c.responseWritten = true
	buffer := protocol.WriteTCPResponse(true, "", nil)
	defer buffer.Release()
	return common.Error(c.writeStream(buffer.Bytes()))
}

func (c *serverConn) Read(p []byte) (n int, err error) {
	n, err = c.Stream.Read(p)
	c.evidence.moveUp(n)
	if n > 0 {
		c.target.asked()
	}
	return n, qtls.WrapError(err)
}

func (c *serverConn) writeStream(p []byte) (int, error) {
	if ahead := c.startup.ahead(len(p)); ahead > 0 {
		n, err := c.writeStream(p[:ahead])
		if err != nil {
			return n, err
		}
		rest, err := c.writeStream(p[ahead:])
		return n + rest, err
	}
	c.startup.beforeWrite(c.Stream, len(p))
	c.watch.writing(+1)
	defer c.watch.writing(-1)
	return c.Stream.Write(p)
}

func (c *serverConn) Write(p []byte) (n int, err error) {
	c.target.answered()
	c.writeAccess.Lock()
	defer c.writeAccess.Unlock()
	if !c.responseWritten {
		c.responseWritten = true
		buffer := protocol.WriteTCPResponse(true, "", p)
		defer buffer.Release()
		_, err = c.writeStream(buffer.Bytes())
		if err != nil {
			c.evidence.ended("error")
			return 0, qtls.WrapError(err)
		}
		c.evidence.moveDown(len(p))
		return len(p), nil
	}
	n, err = c.writeStream(p)
	c.evidence.moveDown(n)
	if err != nil {
		c.evidence.ended("error")
	}
	return n, qtls.WrapError(err)
}

func (c *serverConn) LocalAddr() net.Addr {
	return M.Socksaddr{}
}

func (c *serverConn) RemoteAddr() net.Addr {
	return M.Socksaddr{}
}

func (c *serverConn) Close() error {
	c.target.closed()
	c.evidence.close()
	c.Stream.CancelRead(0)
	if c.interrupted.Load() {
		return nil // the reset has ended the stream
	}
	err := c.Stream.Close()
	// quic-go's Stream.Close does not unblock a Write blocked on flow control,
	// but a past write deadline does; buffered data and the FIN are unaffected.
	c.Stream.SetWriteDeadline(time.Now())
	return err
}
