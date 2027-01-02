package hachimi

// Split upload and download: a client uses two connections, one for each
// direction, as XHTTP does with its download settings. Each is a complete
// hachimi connection with its own dialer (plain UDP or mambo), handshake,
// congestion controller, FEC and path selection, and carries traffic both
// ways: the acknowledgments of the download travel on the download connection.
//
//   - Both authenticate with the header protocol.HeaderSplit and a random ID
//     they share. They may reach different ports of the server, hence
//     different inbounds, as long as one process serves them.
//   - TCP: the client opens a stream on each. The one on the upload connection
//     is a normal request. The one on the download connection names it
//     (protocol.FrameTypeDownloadRequest) and carries the response.
//   - UDP: the client sends datagrams on the upload connection, the server on
//     the download connection. The session ID is the same.
//   - The two live and die together. There is no fallback to one connection.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/transport/hachimi/internal/protocol"
	qtls "github.com/sagernet/sing-quic"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

const (
	splitUpload   = "upload"
	splitDownload = "download"

	// splitTimeout is how long the server keeps one connection, or one
	// stream, without its other half. Longer than a handshake may take.
	splitTimeout = 20 * time.Second
)

// ---- client ----

// DownloadOptions is where the download connection goes. Everything else it
// shares with the upload connection.
type DownloadOptions struct {
	Dialer        N.Dialer
	ServerAddress M.Socksaddr
	Carrier       string // see ClientOptions
	// Applied synchronously to a private options copy, before NewClient
	// validates it. The upload owns identity, session pairing and reporting.
	// Nil preserves the original API for callers outside the outbound.
	Configure func(*ClientOptions)
}

// newDownloadClient makes the client whose offerNew opens the download
// connections of the client made from options.
func newDownloadClient(options ClientOptions) (*Client, error) {
	if len(options.ServerPorts) > 0 {
		return nil, E.New("download and server_ports (port hopping) cannot be used together")
	}
	options.Dialer = options.Download.Dialer
	options.ServerAddress = options.Download.ServerAddress
	if configure := options.Download.Configure; configure != nil {
		configure(&options)
	}
	options.Carrier, options.downloads = options.Download.Carrier, true
	options.Download = nil
	options.Report = nil // the upload connection takes it
	options.TLSConfig = options.TLSConfig.Clone()
	if options.Logger != nil {
		options.Logger = prefixLogger{options.Logger, "download: "}
	}
	return NewClient(options)
}

// offerPair opens both connections at once. The result is the upload
// connection, which stands for the pair.
func (c *Client) offerPair(ctx context.Context) (*clientQUICConnection, error) {
	var id [16]byte
	_, err := rand.Read(id[:])
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	open := func(client *Client, direction string) *clientQUICConnection {
		conn, err := client.offerNew(ctx, direction+" "+hex.EncodeToString(id[:]))
		if err != nil {
			cancel(E.Cause(err, direction, " connection")) // the first one counts
			return nil
		}
		return conn
	}
	opened := make(chan *clientQUICConnection, 1)
	go func() {
		opened <- open(c.download, splitDownload)
	}()
	upload := open(c, splitUpload)
	download := <-opened
	if upload == nil || download == nil {
		err = context.Cause(ctx)
		for _, conn := range []*clientQUICConnection{upload, download} {
			if conn != nil {
				conn.closeWithError(err)
			}
		}
		return nil, err
	}
	upload.download = download
	download.upload.Store(upload)
	go func() {
		<-download.connDone
		upload.closeWithError(E.Cause(download.connErr, "download connection"))
	}()
	go func() {
		<-upload.connDone
		download.closeWithError(os.ErrClosed)
	}()
	if c.logger != nil {
		c.logger.Info("split: upload to ", upload.quicConn.RemoteAddr(), ", download from ", download.quicConn.RemoteAddr())
	}
	if w := upload.watch; w != nil && w.evidence != nil {
		w.evidence.record("pair", nil, nil)
	}
	return upload, nil
}

// requestDownload asks for the response on the download connection. It goes
// out with the request, so it costs no round trip.
func (c *clientConn) requestDownload() error {
	if c.receive == c.Stream || c.downloadRequested {
		return nil
	}
	c.downloadRequested = true
	buffer := protocol.WriteDownloadRequest(uint64(c.Stream.StreamID()))
	defer buffer.Release()
	_, err := c.receive.Write(buffer.Bytes())
	if err != nil {
		return err
	}
	return c.receive.Close()
}

func (c *clientConn) SetReadDeadline(t time.Time) error {
	return c.receive.SetReadDeadline(t)
}

func (c *clientConn) SetDeadline(t time.Time) error {
	return E.Errors(c.Stream.SetWriteDeadline(t), c.receive.SetReadDeadline(t))
}

// prefixLogger tells the logs of the two connections apart.
type prefixLogger struct {
	logger.Logger
	prefix string
}

func (l prefixLogger) Debug(args ...any) { l.Logger.Debug(append([]any{l.prefix}, args...)...) }
func (l prefixLogger) Info(args ...any)  { l.Logger.Info(append([]any{l.prefix}, args...)...) }
func (l prefixLogger) Warn(args ...any)  { l.Logger.Warn(append([]any{l.prefix}, args...)...) }
func (l prefixLogger) Error(args ...any) { l.Logger.Error(append([]any{l.prefix}, args...)...) }

// ---- server ----

// splitHalf is one connection of a pair.
type splitHalf struct {
	quicConn *quic.Conn
	close    func(error)
}

// serverSplit is the pair as the server sees it.
type serverSplit struct {
	key   string
	timer *time.Timer

	// Written with serverSplits.access held until ready, then only read.
	upload, download *splitHalf

	ready     chan struct{} // closed with both halves there
	done      chan struct{} // closed when the pair ends
	closeOnce sync.Once

	access  sync.Mutex
	streams map[uint64]chan downloadHalf // by the ID on the upload connection
}

// serverSplits holds the pairs that wait for their other half. The halves may
// come in through different services.
var serverSplits = struct {
	access  sync.Mutex
	pending map[string]*serverSplit
}{pending: make(map[string]*serverSplit)}

// joinServerSplit adds an authenticated connection to its pair. The key holds
// the password too: users cannot join each other's pairs. It returns nil for
// a header that makes no sense or a direction that is taken.
func joinServerSplit(password, header string, half *splitHalf) (split *serverSplit, direction string) {
	direction, id, _ := strings.Cut(header, " ")
	if len(id) != 32 || direction != splitUpload && direction != splitDownload {
		return nil, ""
	}
	key := id + password
	serverSplits.access.Lock()
	defer serverSplits.access.Unlock()
	split = serverSplits.pending[key]
	if split == nil {
		split = &serverSplit{
			key:     key,
			ready:   make(chan struct{}),
			done:    make(chan struct{}),
			streams: make(map[uint64]chan downloadHalf),
		}
		split.timer = time.AfterFunc(splitTimeout, split.expire)
		serverSplits.pending[key] = split
	}
	place := &split.upload
	if direction == splitDownload {
		place = &split.download
	}
	if *place != nil {
		return nil, ""
	}
	*place = half
	if split.upload != nil && split.download != nil {
		split.timer.Stop()
		delete(serverSplits.pending, key)
		close(split.ready)
	}
	return split, direction
}

// leave removes the pair from the waiting ones and reports whether it was there.
func (s *serverSplit) leave() bool {
	serverSplits.access.Lock()
	defer serverSplits.access.Unlock()
	if serverSplits.pending[s.key] != s {
		return false
	}
	s.timer.Stop()
	delete(serverSplits.pending, s.key)
	return true
}

func (s *serverSplit) expire() {
	if s.leave() {
		s.close(E.New("split: the other connection did not come"))
	}
}

// close ends both connections.
func (s *serverSplit) close(err error) {
	s.closeOnce.Do(func() {
		s.leave() // from here on nobody joins
		close(s.done)
		for _, half := range []*splitHalf{s.upload, s.download} {
			if half != nil {
				half.close(err)
			}
		}
	})
}

// complete says whether both halves are there. s may be nil.
func (s *serverSplit) complete() bool {
	if s == nil {
		return false
	}
	select {
	case <-s.ready:
		return true
	default:
		return false
	}
}

// replyConn is the connection that carries what the server sends for the
// upload connection; nil for the download connection and for half a pair.
func (s *serverSplit) replyConn(direction string) *quic.Conn {
	if direction != splitUpload {
		return nil
	}
	select {
	case <-s.ready:
		return s.download.quicConn
	default:
		return nil
	}
}

// meeting is where the two streams of one TCP connection find each other;
// either may come first.
func (s *serverSplit) meeting(streamID uint64) chan downloadHalf {
	s.access.Lock()
	defer s.access.Unlock()
	meeting := s.streams[streamID]
	if meeting == nil {
		meeting = make(chan downloadHalf)
		s.streams[streamID] = meeting
	}
	return meeting
}

func (s *serverSplit) endMeeting(streamID uint64) {
	s.access.Lock()
	delete(s.streams, streamID)
	s.access.Unlock()
}

// downloadHalf is a stream of the download connection, with what writing to it
// goes by: that connection and its inbound, which the upload's may differ from.
type downloadHalf struct {
	stream   *quic.Stream
	quicConn *quic.Conn
	watch    *connWatch
	startup  bool // stream_startup
}

// bring hands over a stream of the download connection.
func (s *serverSplit) bring(streamID uint64, half downloadHalf) error {
	defer s.endMeeting(streamID)
	timer := time.NewTimer(splitTimeout)
	defer timer.Stop()
	select {
	case s.meeting(streamID) <- half:
		return nil
	case <-timer.C:
		return E.New("split: no request for the download stream")
	case <-s.done:
		return net.ErrClosed
	}
}

// fetch waits for the download stream of a request.
func (s *serverSplit) fetch(streamID uint64) (downloadHalf, error) {
	defer s.endMeeting(streamID)
	timer := time.NewTimer(splitTimeout)
	defer timer.Stop()
	select {
	case half := <-s.meeting(streamID):
		return half, nil
	case <-timer.C:
		return downloadHalf{}, E.New("split: no download stream for the request")
	case <-s.done:
		return downloadHalf{}, net.ErrClosed
	}
}

// joinSplit is called when the connection has authenticated.
func (s *serverSession[U]) joinSplit(password, header string, response http.Header) {
	split, direction := joinServerSplit(password, header, &splitHalf{s.quicConn, s.closeWithError})
	if split == nil {
		return // no answer in the response: the client gives up
	}
	s.split, s.splitDirection = split, direction
	response.Set(protocol.HeaderSplit, "1")
	go func() {
		select {
		case <-s.connDone:
		case <-s.quicConn.Context().Done():
		case <-split.done:
			return
		}
		split.close(E.Cause(net.ErrClosed, "split: the other connection ended"))
	}()
}

func (s *serverSession[U]) handleDownloadStream(stream *quic.Stream) error {
	streamID, err := protocol.ReadDownloadRequest(stream)
	if err != nil {
		return E.Cause(err, "read download request")
	}
	start := time.Now()
	err = s.split.bring(streamID, downloadHalf{stream, s.quicConn, s.watch, s.congestion.StreamStartup})
	if err == nil {
		s.watch.paired(time.Since(start), "after download stream %d the request came", streamID)
	}
	return err
}

// splitServerConn writes to the stream of the download connection and reads
// from that of the upload connection.
type splitServerConn struct {
	serverConn
	upload *quic.Stream
}

func (c *splitServerConn) Read(p []byte) (n int, err error) {
	n, err = c.upload.Read(p)
	c.evidence.moveUp(n)
	if n > 0 {
		c.target.asked()
	}
	return n, qtls.WrapError(err)
}

func (c *splitServerConn) SetReadDeadline(t time.Time) error {
	return c.upload.SetReadDeadline(t)
}

func (c *splitServerConn) SetDeadline(t time.Time) error {
	return E.Errors(c.upload.SetReadDeadline(t), c.serverConn.SetWriteDeadline(t))
}

func (c *splitServerConn) Close() error {
	c.upload.CancelRead(0)
	return c.serverConn.Close()
}
