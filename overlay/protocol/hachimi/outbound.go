package hachimi

import (
	"context"
	"net"
	"os"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/common/dialer"
	"github.com/sagernet/sing-box/common/tls"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/hachimi"
	qtls "github.com/sagernet/sing-quic"
	"github.com/sagernet/sing/common"
	"github.com/sagernet/sing/common/bufio"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

func RegisterOutbound(registry *outbound.Registry) {
	outbound.Register[option.HachimiOutboundOptions](registry, C.TypeHachimi, NewOutbound)
}

var (
	_ adapter.Outbound                = (*Outbound)(nil)
	_ adapter.InterfaceUpdateListener = (*Outbound)(nil)
	_ adapter.IdleConnectionKeeper    = (*Outbound)(nil)
	_ adapter.OutboundWithMultiplex   = (*Outbound)(nil)
)

type Outbound struct {
	outbound.Adapter
	logger logger.ContextLogger
	client *hachimi.Client

	reporter *hachimi.Reporter
	detour   *reportDetour // nil: lines go to the server over its own connection only
}

func NewOutbound(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, options option.HachimiOutboundOptions) (adapter.Outbound, error) {
	if options.TLS == nil || !options.TLS.Enabled {
		return nil, C.ErrTLSRequired
	}
	tlsConfig, err := tls.NewClientWithOptions(tls.ClientOptions{
		Context:        ctx,
		Logger:         logger,
		ServerAddress:  options.Server,
		Options:        common.PtrValueOrDefault(options.TLS),
		DomainResolver: options.DomainResolver,
	})
	if err != nil {
		return nil, err
	}
	obfs, err := obfsOptions(options.Obfs)
	if err != nil {
		return nil, err
	}
	congestionSettings, err := congestionOptions(options.MaxMbps, time.Duration(options.QueueTarget), options.ExperimentalCongestion)
	if err != nil {
		return nil, err
	}
	outboundDialer, err := dialer.NewWithOptions(dialer.Options{
		Context:        ctx,
		Options:        options.DialerOptions,
		RemoteIsDomain: options.ServerIsDomain(),
	})
	if err != nil {
		return nil, err
	}
	var download *hachimi.DownloadOptions
	if options.Download != nil {
		download, err = downloadOptions(ctx, options)
		if err == nil {
			err = configureDownloadLeg(ctx, logger, options, download)
		}
		if err != nil {
			return nil, E.Cause(err, "download")
		}
	}
	reporter, err := newReporter(ctx, tag, options)
	if err != nil {
		return nil, err
	}
	detour, err := newReportDetour(ctx, logger, options.LogReport)
	if err != nil {
		return nil, err
	}
	networkList := options.Network.Build()
	client, err := hachimi.NewClient(hachimi.ClientOptions{
		Context:         ctx,
		Dialer:          outboundDialer,
		Logger:          logger,
		ServerAddress:   options.ServerOptions.Build(),
		ServerPorts:     options.ServerPorts,
		HopInterval:     time.Duration(options.HopInterval),
		HopIntervalMax:  time.Duration(options.HopIntervalMax),
		MeowPassword:    obfs.meowPassword,
		MeowAdaptiveMTU: obfs.adaptiveMTU,
		MeowFEC:         obfs.fec,
		Trace:           options.HachimiTrace,
		Password:        options.Password,
		TLSConfig:       tlsConfig,
		QUICOptions: qtls.QUICOptions{
			IdleTimeout:             options.IdleTimeout.Build(),
			KeepAlivePeriod:         options.KeepAlivePeriod.Build(),
			StreamReceiveWindow:     options.StreamReceiveWindow.Value(),
			ConnectionReceiveWindow: options.ConnectionReceiveWindow.Value(),
			MaxConcurrentStreams:    options.MaxConcurrentStreams,
			InitialPacketSize:       options.InitialPacketSize,
			DisablePathMTUDiscovery: options.DisablePathMTUDiscovery,
		},
		UDPDisabled:    !common.Contains(networkList, N.NetworkUDP),
		ChromeParrot:   !options.DisableChromeParrot,
		Congestion:     congestionSettings,
		PathSelection:  pathSelectionOptions(options.PathSelection),
		HandshakePorts: handshakePorts(options),
		Download:       download,
		Report:         reporter,
	})
	if err != nil {
		return nil, err
	}
	adapterBase := outbound.NewAdapterWithDialerOptions(C.TypeHachimi, tag, networkList, options.DialerOptions)
	if d := options.Download; d != nil && d.Dialer != nil {
		if dep := d.Dialer.Detour.Tag; dep != "" && dep != options.Detour.Tag {
			adapterBase = outbound.NewAdapter(C.TypeHachimi, tag, networkList, append(adapterBase.Dependencies(), dep))
		}
	}
	return &Outbound{
		Adapter: adapterBase,
		logger:  logger,
		client:  client,

		reporter: reporter,
		detour:   detour,
	}, nil
}

func (h *Outbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	switch N.NetworkName(network) {
	case N.NetworkTCP:
		h.logger.InfoContext(ctx, "outbound connection to ", destination)
		return h.client.DialConn(ctx, destination)
	case N.NetworkUDP:
		conn, err := h.ListenPacket(ctx, destination)
		if err != nil {
			return nil, err
		}
		return bufio.NewBindPacketConn(conn, destination), nil
	default:
		return nil, E.New("unsupported network: ", network)
	}
}

func (h *Outbound) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	h.logger.InfoContext(ctx, "outbound packet connection to ", destination)
	return h.client.ListenPacket(ctx)
}

func (h *Outbound) InterfaceUpdated(ctx context.Context) {
	h.client.CloseWithError(E.New("network changed"))
}

func (h *Outbound) MultiplexEnabled() bool {
	return true
}

func (h *Outbound) SetKeepIdleConnections(keep bool) {
	h.client.SetKeepIdleConnections(keep)
}

func (h *Outbound) CloseIdleConnections() {
	h.client.CloseIdleConnections()
}

func (h *Outbound) Start(stage adapter.StartStage, scope *adapter.Scope) error {
	if stage == adapter.StartStateStarted && h.detour != nil {
		go h.reporter.ServeDetour(scope.Context(), h.logger, h.detour.transport, h.detour.url)
	}
	if stage != adapter.StartStateInitialize {
		return nil
	}
	scope.Add(func() error {
		return h.client.CloseWithError(os.ErrClosed)
	})
	return nil
}

// downloadOptions is the outbound's own server and dialer with what the
// download object changes.
func downloadOptions(ctx context.Context, options option.HachimiOutboundOptions) (*hachimi.DownloadOptions, error) {
	if options.Download.ServerPort == 0 {
		return nil, E.New("missing server_port")
	}
	server := options.ServerOptions
	server.ServerPort = options.Download.ServerPort
	if options.Download.Server != "" {
		server.Server = options.Download.Server
	}
	dialerOptions := options.DialerOptions
	if opts := options.Download.Dialer; opts != nil {
		if opts.Mambo {
			return nil, E.New("use download.mambo, not download.dialer.mambo")
		}
		dialerOptions = *opts
	}
	dialerOptions.Mambo = options.Download.Mambo
	downloadDialer, err := dialer.NewWithOptions(dialer.Options{
		Context:        ctx,
		Options:        dialerOptions,
		RemoteIsDomain: server.ServerIsDomain(),
	})
	if err != nil {
		return nil, err
	}
	return &hachimi.DownloadOptions{Dialer: downloadDialer, ServerAddress: server.Build()}, nil
}

func pathSelectionOptions(options *option.HachimiPathSelection) hachimi.PathSelectionOptions {
	if options == nil {
		return hachimi.PathSelectionOptions{}
	}
	return hachimi.PathSelectionOptions{
		Enabled:       options.Enabled,
		Candidates:    options.Candidates,
		ProbeInterval: time.Duration(options.ProbeInterval),
		Margin:        time.Duration(options.Margin),
	}
}

// handshakePorts is one default for every carrier. Only a client that shows
// the handshake of Chrome keeps to one: a browser does not open several.
func handshakePorts(options option.HachimiOutboundOptions) int {
	if options.HandshakePorts != 0 {
		return options.HandshakePorts
	}
	if options.Obfs == nil && !options.DisableChromeParrot {
		return 1
	}
	return hachimi.DefaultHandshakePorts
}
