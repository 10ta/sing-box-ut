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
	Context            context.Context
	Logger             logger.Logger
	Trace              bool // every diagnostic log of this service
	MeowPassword       string
	MeowAdaptiveMTU    bool
	MeowFEC            bool
	GeckoPassword      string
	GeckoMinPacketSize int
	GeckoMaxPacketSize int
	TLSConfig          aTLS.ServerConfig
	QUICOptions        qtls.QUICOptions
	UDPDisabled        bool
	UDPTimeout         time.Duration
	Handler            ServerHandler
	MasqueradeHandler  http.Handler
	// hachimi: the congestion controller of every connection the service accepts.
	Congestion congestion.Options
}

type ServerHandler interface {
	N.TCPConnectionHandlerEx
	N.UDPConnectionHandlerEx
}

type Service[U comparable] struct {
	ctx                context.Context
	logger             logger.Logger
	trace              bool
	meowPassword       string
	meowAdaptiveMTU    bool
	meowFEC            bool
	fecConn            *fecServerConn
	geckoPassword      string
	geckoMinPacketSize int
	geckoMaxPacketSize int
	tlsConfig          aTLS.ServerConfig
	quicConfig         *quic.Config
	userMap            map[string]U
	udpDisabled        bool
	udpTimeout         time.Duration
	handler            ServerHandler
	masqueradeHandler  http.Handler
	quicListener       io.Closer
	congestion         congestion.Options
}

func NewService[U comparable](options ServiceOptions) (*Service[U], error) {
	quicConfig := &quic.Config{
		DisablePathMTUDiscovery:        !(runtime.GOOS == "windows" || runtime.GOOS == "linux" || runtime.GOOS == "android" || runtime.GOOS == "darwin"),
		EnableDatagrams:                !options.UDPDisabled,
		MaxIncomingStreams:             1 << 60,
		InitialStreamReceiveWindow:     hysteria.DefaultStreamReceiveWindow,
		MaxStreamReceiveWindow:         hysteria.DefaultStreamReceiveWindow,
		InitialConnectionReceiveWindow: hysteria.DefaultConnReceiveWindow,
		MaxConnectionReceiveWindow:     hysteria.DefaultConnReceiveWindow,
		MaxIdleTimeout:                 hysteria.DefaultMaxIdleTimeout,
		KeepAlivePeriod:                hysteria.DefaultKeepAlivePeriod,
		DisablePathManager:             true,
	}
	if options.MeowAdaptiveMTU {
		if err := validateAdaptiveMTU(options.MeowPassword, options.QUICOptions.InitialPacketSize, false); err != nil {
			return nil, err
		}
	}
	qtls.ApplyQUICOptions(quicConfig, options.QUICOptions)
	if options.MasqueradeHandler == nil {
		options.MasqueradeHandler = http.NotFoundHandler()
	}
	if len(options.TLSConfig.NextProtos()) == 0 {
		options.TLSConfig.SetNextProtos([]string{http3.NextProtoH3})
	}
	if options.MeowPassword != "" {
		if options.GeckoPassword != "" {
			return nil, E.New("meow and gecko cannot be combined")
		}
		configureMeow(quicConfig, &options.Congestion, options.MeowAdaptiveMTU)
		if options.MeowFEC {
			configureMeowFEC(quicConfig, &options.Congestion)
		}
	}
	if options.GeckoPassword != "" {
		if options.GeckoMinPacketSize == 0 {
			options.GeckoMinPacketSize = geckoDefaultMinPacketSize
		}
		if options.GeckoMaxPacketSize == 0 {
			options.GeckoMaxPacketSize = geckoDefaultMaxPacketSize
		}
		if options.GeckoMinPacketSize <= 0 || options.GeckoMinPacketSize > options.GeckoMaxPacketSize || options.GeckoMaxPacketSize > geckoMaxOnWireSize {
			return nil, E.New("gecko: invalid packet size range")
		}
	}
	return &Service[U]{
		ctx:                options.Context,
		logger:             options.Logger,
		trace:              options.Trace,
		meowPassword:       options.MeowPassword,
		meowAdaptiveMTU:    options.MeowAdaptiveMTU,
		meowFEC:            options.MeowFEC,
		geckoPassword:      options.GeckoPassword,
		geckoMinPacketSize: options.GeckoMinPacketSize,
		geckoMaxPacketSize: options.GeckoMaxPacketSize,
		tlsConfig:          options.TLSConfig,
		quicConfig:         quicConfig,
		userMap:            make(map[string]U),
		udpDisabled:        options.UDPDisabled,
		udpTimeout:         options.UDPTimeout,
		handler:            options.Handler,
		masqueradeHandler:  options.MasqueradeHandler,
		congestion:         options.Congestion,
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
	} else if s.geckoPassword != "" {
		options.PacketCodec = NewGeckoCodec([]byte(s.geckoPassword), s.geckoMinPacketSize, s.geckoMaxPacketSize)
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
			s.masqueradeHandler.ServeHTTP(w, r)
			return
		}
		s.authUser = user
		s.authenticated = true
		// hachimi: always our own controller; a client's Rx (Brutal) is ignored.
		cc := pathCongestion(s.congestion, M.SocksaddrFromNet(s.quicConn.RemoteAddr()), s.geckoPassword != "")
		if s.fecConn != nil {
			cc.LossPatience = s.fecConn.lossPatience(s.quicConn.RemoteAddr)
		}
		sender := congestion.NewSender(s.quicConn.InitialPacketSize(), cc)
		s.quicConn.SetCongestionControl(sender)
		s.startTrace(sender)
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
	} else {
		s.masqueradeHandler.ServeHTTP(w, r)
	}
}

func (s *serverSession[U]) dispatchStream(frameType http3.FrameType, stream *quic.Stream, err error) (bool, error) {
	if !s.authenticated || err != nil {
		return false, nil
	}
	if frameType != protocol.FrameTypeTCPRequest {
		return false, nil
	}
	_, err = quicvarint.Read(quicvarint.NewReader(stream))
	if err != nil {
		s.logger.Error(E.Cause(err, "seek frame type"))
		return true, nil
	}
	go func() {
		hErr := s.handleStream(stream)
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
	conn := &serverConn{Stream: stream}
	conn.startup.init(stream, s.congestion.StreamStartup)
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
	writeAccess     sync.Mutex
	startup         streamStartup
	responseWritten bool
}

func (c *serverConn) HandshakeFailure(err error) error {
	c.writeAccess.Lock()
	defer c.writeAccess.Unlock()
	if c.responseWritten {
		return os.ErrInvalid
	}
	c.responseWritten = true
	buffer := protocol.WriteTCPResponse(false, err.Error(), nil)
	defer buffer.Release()
	return common.Error(c.writeStream(buffer.Bytes()))
}

func (c *serverConn) HandshakeSuccess() error {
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
	return n, qtls.WrapError(err)
}

func (c *serverConn) writeStream(p []byte) (int, error) {
	c.startup.beforeWrite(c.Stream, len(p))
	return c.Stream.Write(p)
}

func (c *serverConn) Write(p []byte) (n int, err error) {
	c.writeAccess.Lock()
	defer c.writeAccess.Unlock()
	if !c.responseWritten {
		c.responseWritten = true
		buffer := protocol.WriteTCPResponse(true, "", p)
		defer buffer.Release()
		_, err = c.writeStream(buffer.Bytes())
		if err != nil {
			return 0, qtls.WrapError(err)
		}
		return len(p), nil
	}
	n, err = c.writeStream(p)
	return n, qtls.WrapError(err)
}

func (c *serverConn) LocalAddr() net.Addr {
	return M.Socksaddr{}
}

func (c *serverConn) RemoteAddr() net.Addr {
	return M.Socksaddr{}
}

func (c *serverConn) Close() error {
	c.Stream.CancelRead(0)
	err := c.Stream.Close()
	// quic-go's Stream.Close does not unblock a Write blocked on flow control,
	// but a past write deadline does; buffered data and the FIN are unaffected.
	c.Stream.SetWriteDeadline(time.Now())
	return err
}
