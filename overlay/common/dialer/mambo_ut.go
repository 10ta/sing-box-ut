package dialer

import (
	"context"
	"net"
	"net/netip"
	"syscall"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/listener"
	"github.com/sagernet/sing-box/common/mambo"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing/common"
	"github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/bufio"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"
)

var _ ParallelNetworkDialer = (*mamboDialer)(nil)

// mamboDialer is what the dial option "mambo" makes of the default dialer:
// UDP goes to a server that runs Mimic, in segments of a TCP connection for
// each UDP socket. TCP is left alone. It never falls back to plain UDP.
//
// The default dialer still decides on the way out (interface, address,
// routing mark, network namespace): it opens a UDP socket to the server,
// which sends nothing, and the connection takes the same way.
type mamboDialer struct {
	logger   logger.ContextLogger
	dialer   *DefaultDialer
	platform mamboPlatform
}

// mamboPlatform opens connections elsewhere if this process may not: the
// Android app has it done by its root process.
type mamboPlatform interface {
	DialMambo(options mambo.Options) (net.Conn, error)
}

func newMamboDialer(ctx context.Context, dialer *DefaultDialer) N.Dialer {
	d := &mamboDialer{logger: logger.NOP(), dialer: dialer}
	d.platform, _ = service.FromContext[adapter.PlatformInterface](ctx).(mamboPlatform)
	if factory := service.FromContext[log.Factory](ctx); factory != nil {
		tag := "dialer"
		if inbound := adapter.ContextFrom(ctx); inbound != nil && inbound.Outbound != "" {
			tag = "outbound/" + inbound.Outbound
		}
		d.logger = factory.NewLogger(tag)
	}
	return d
}

func (d *mamboDialer) dial(ctx context.Context, destination M.Socksaddr) (net.Conn, error) {
	if !destination.Addr.IsValid() || destination.Addr.IsUnspecified() {
		return nil, E.New("mambo: carries packets to one server only, not to ", destination)
	}
	route, err := d.dialer.DialContext(ctx, N.NetworkUDP, destination)
	if err != nil {
		return nil, err
	}
	defer route.Close()
	syscallConn, isSyscallConn := common.Cast[syscall.Conn](route)
	if !isSyscallConn {
		return nil, E.New("mambo: no access to the socket")
	}
	rawConn, err := syscallConn.SyscallConn()
	if err != nil {
		return nil, err
	}
	options := mambo.Options{
		Logger: d.logger,
		Route:  rawConn,
		Local:  M.AddrFromNet(route.LocalAddr()).Unmap(),
		Remote: destination.AddrPort(),
		MTU:    1500,
	}
	if d.dialer.networkManager != nil {
		netInterface, err := d.dialer.networkManager.InterfaceFinder().ByAddr(options.Local)
		if err == nil && netInterface.MTU > 0 {
			options.MTU = netInterface.MTU
		}
	}
	if d.platform != nil {
		return d.platform.DialMambo(options)
	}
	return listener.ListenNetworkNamespace[net.Conn](ctx, d.dialer.netns, func() (net.Conn, error) {
		conn, err := mambo.Dial(options)
		if err != nil {
			return nil, err
		}
		return conn, nil
	})
}

func (d *mamboDialer) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	if N.NetworkName(network) != N.NetworkUDP {
		return d.dialer.DialContext(ctx, network, destination)
	}
	conn, err := d.dial(ctx, destination)
	return d.dialer.trackConn(ctx, destination, conn, err)
}

func (d *mamboDialer) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	conn, err := d.dial(ctx, destination)
	if err != nil {
		return nil, err
	}
	return d.dialer.trackPacketConn(ctx, destination, &mamboPacketConn{
		NetPacketConn: bufio.NewUnbindPacketConnWithAddr(conn, destination),
		destination:   destination,
	}, nil)
}

func (d *mamboDialer) DialParallelNetwork(ctx context.Context, network string, destination M.Socksaddr, destinationAddresses []netip.Addr, strategy *C.NetworkStrategy, fallbackDelay time.Duration) (net.Conn, error) {
	if N.NetworkName(network) != N.NetworkUDP {
		return d.dialer.DialParallelNetwork(ctx, network, destination, destinationAddresses, strategy, fallbackDelay)
	}
	if len(destinationAddresses) == 0 {
		return d.DialContext(ctx, network, destination)
	}
	return N.DialSerial(ctx, d, network, destination, destinationAddresses)
}

func (d *mamboDialer) ListenSerialNetworkPacket(ctx context.Context, destination M.Socksaddr, destinationAddresses []netip.Addr, _ *C.NetworkStrategy) (net.PacketConn, netip.Addr, error) {
	if len(destinationAddresses) == 0 {
		destinationAddresses = []netip.Addr{destination.Addr}
	}
	return N.ListenSerial(ctx, d, destination, destinationAddresses)
}

func (d *mamboDialer) Upstream() any {
	return d.dialer
}

// mamboPacketConn has one destination: what is meant for another one must not
// arrive there.
type mamboPacketConn struct {
	N.NetPacketConn
	destination M.Socksaddr
}

func (c *mamboPacketConn) check(destination M.Socksaddr) error {
	if destination.Unwrap() != c.destination.Unwrap() {
		return E.New("mambo: carries packets to ", c.destination, " only, not to ", destination)
	}
	return nil
}

func (c *mamboPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	err := c.check(M.SocksaddrFromNet(addr))
	if err != nil {
		return 0, err
	}
	return c.NetPacketConn.WriteTo(p, addr)
}

func (c *mamboPacketConn) WritePacket(buffer *buf.Buffer, destination M.Socksaddr) error {
	err := c.check(destination)
	if err != nil {
		buffer.Release()
		return err
	}
	return c.NetPacketConn.WritePacket(buffer, destination)
}
