package backend

// Linux and rooted Android. Nothing here touches firewall rules, routes or
// other global state, and the kernel takes everything back when the process
// ends, however it ends.
//
// The port is reserved by a TCP socket put into the established state with
// TCP_REPAIR, which exchanges no packets. A filter drops all it receives. So
// the kernel finds an owner for the peer's segments and sends no reset, and
// no other program can use the same pair of endpoints. Closed in repair mode,
// it sends nothing either.
//
// Segments leave through a raw socket and are read from a packet socket. That
// one, unlike a raw socket, tells where the kernel (GRO) merged segments:
// their boundaries are the boundaries of datagrams.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/10ta/sing-box-ut/tools/manbo/internal/mimic"
)

const (
	socketBuffer = 8 << 20

	vnetHeaderLen = 10
	vnetNeedsSum  = 1 // checksum left to do: the packet never left the machine, or was merged
	vnetSumValid  = 2 // checked by the network card
	vnetGSOTCPv4  = 1
	vnetGSOTCPv6  = 4
	vnetGSOECN    = 0x80

	// androidUnprotected is the "protected from VPN" bit of Android's routing
	// marks, what VpnService.protect sets: without it our packets would go
	// into the VPN of the app that uses us.
	androidUnprotected = 0x20000
)

type linuxBackend struct {
	options Options
	index   int // of options.Interface
	family  int
}

func New(options Options) (Backend, error) {
	b := &linuxBackend{options: options, family: unix.AF_INET6}
	if options.Remote.Addr().Is4() {
		b.family = unix.AF_INET
	}
	if runtime.GOOS == "android" && options.Mark == 0 {
		b.options.Mark = androidUnprotected
	}
	if options.Interface != "" {
		iface, err := net.InterfaceByName(options.Interface)
		if err != nil {
			return nil, err
		}
		b.index = iface.Index
	}
	return b, nil
}

func (b *linuxBackend) Close() error { return nil }

func (b *linuxBackend) Now() time.Duration {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts); err != nil {
		panic(err) // needs Linux 2.6.39
	}
	return time.Duration(ts.Nano())
}

// socket opens a socket whose packets take the configured route.
func (b *linuxBackend) socket(kind, protocol int) (int, error) {
	fd, err := unix.Socket(b.family, kind|unix.SOCK_CLOEXEC, protocol)
	if err != nil {
		return -1, err
	}
	if b.options.Mark != 0 {
		err = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_MARK, int(b.options.Mark))
	}
	if err == nil && b.options.Interface != "" {
		err = unix.BindToDevice(fd, b.options.Interface)
	}
	if err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

func (b *linuxBackend) route() (local netip.Addr, mtu int, err error) {
	fd, err := b.socket(unix.SOCK_DGRAM, 0)
	if err != nil {
		return netip.Addr{}, 0, err
	}
	defer unix.Close(fd)
	// connecting a UDP socket looks up the route and sends nothing
	if err = unix.Connect(fd, sockaddr(b.options.Remote)); err != nil {
		return netip.Addr{}, 0, fmt.Errorf("no route to %v: %w", b.options.Remote.Addr(), err)
	}
	name, err := unix.Getsockname(fd)
	if err != nil {
		return netip.Addr{}, 0, err
	}
	if b.family == unix.AF_INET {
		mtu, err = unix.GetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_MTU)
	} else {
		mtu, err = unix.GetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_MTU)
	}
	return addrPort(name).Addr(), mtu, err
}

func (b *linuxBackend) Route() (netip.Addr, error) {
	local, _, err := b.route()
	return local, err
}

type linuxConn struct {
	flow *mimic.Flow
	mtu  int
	hold int
	send int
	recv *os.File
	raw  syscall.RawConn
	oob  []byte
}

func (b *linuxBackend) Open() (_ Conn, err error) {
	local, mtu, err := b.route()
	if err != nil {
		return nil, err
	}
	c := &linuxConn{mtu: mtu, hold: -1, send: -1, oob: make([]byte, unix.CmsgSpace(20))}
	defer func() {
		if err != nil {
			c.Release()
		}
	}()
	if err = c.reserve(b, local); err != nil {
		return nil, fmt.Errorf("reserve a TCP port: %w", err)
	}
	if err = c.openRecv(b); err != nil {
		return nil, fmt.Errorf("open a packet socket: %w", err)
	}
	if err = c.openSend(b); err != nil {
		return nil, fmt.Errorf("open a raw socket: %w", err)
	}
	return c, nil
}

func (c *linuxConn) reserve(b *linuxBackend, local netip.Addr) (err error) {
	if c.hold, err = b.socket(unix.SOCK_STREAM, 0); err != nil {
		return err
	}
	if err = dropAll(c.hold); err != nil {
		return err
	}
	// Bind first: repair mode would share a port others have bound.
	if err = unix.Bind(c.hold, sockaddr(netip.AddrPortFrom(local, 0))); err != nil {
		return err
	}
	if err = unix.SetsockoptInt(c.hold, unix.IPPROTO_TCP, unix.TCP_REPAIR, 1); err != nil {
		return fmt.Errorf("TCP_REPAIR (needs CAP_NET_ADMIN): %w", err)
	}
	if err = unix.Connect(c.hold, sockaddr(b.options.Remote)); err != nil {
		return err
	}
	name, err := unix.Getsockname(c.hold)
	if err != nil {
		return err
	}
	c.flow, err = mimic.NewFlow(addrPort(name), b.options.Remote)
	return err
}

func (c *linuxConn) openSend(b *linuxBackend) (err error) {
	if c.send, err = b.socket(unix.SOCK_RAW|unix.SOCK_NONBLOCK, unix.IPPROTO_TCP); err != nil {
		return err
	}
	// a raw TCP socket is also given a copy of what comes in
	if err = dropAll(c.send); err != nil {
		return err
	}
	if b.family == unix.AF_INET {
		err = unix.SetsockoptInt(c.send, unix.IPPROTO_IP, unix.IP_MTU_DISCOVER, unix.IP_PMTUDISC_DO)
	} else {
		err = unix.SetsockoptInt(c.send, unix.IPPROTO_IPV6, unix.IPV6_MTU_DISCOVER, unix.IPV6_PMTUDISC_DO)
	}
	if err != nil {
		return err
	}
	setBuffer(c.send, unix.SO_SNDBUFFORCE, unix.SO_SNDBUF)
	if err = unix.Bind(c.send, sockaddr(netip.AddrPortFrom(c.flow.Local.Addr(), 0))); err != nil {
		return err
	}
	return unix.Connect(c.send, sockaddr(netip.AddrPortFrom(c.flow.Remote.Addr(), 0)))
}

func (c *linuxConn) openRecv(b *linuxBackend) error {
	// protocol 0: receives nothing until the filter is in place and it is bound
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_RAW|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	if err = attach(fd, flowFilter(c.flow)); err == nil {
		err = unix.SetsockoptInt(fd, unix.SOL_PACKET, unix.PACKET_VNET_HDR, 1)
	}
	if err == nil {
		err = unix.SetsockoptInt(fd, unix.SOL_PACKET, unix.PACKET_AUXDATA, 1)
	}
	if err == nil {
		setBuffer(fd, unix.SO_RCVBUFFORCE, unix.SO_RCVBUF)
		protocol := uint16(unix.ETH_P_IP)
		if b.family == unix.AF_INET6 {
			protocol = unix.ETH_P_IPV6
		}
		err = unix.Bind(fd, &unix.SockaddrLinklayer{Protocol: htons(protocol), Ifindex: b.index})
	}
	if err != nil {
		unix.Close(fd)
		return err
	}
	c.recv = os.NewFile(uintptr(fd), "manbo")
	c.raw, err = c.recv.SyscallConn()
	return err
}

func (c *linuxConn) Local() netip.AddrPort { return c.flow.Local }
func (c *linuxConn) MTU() int              { return c.mtu }

func (c *linuxConn) Send(frame []byte) error {
	_, err := unix.Write(c.send, frame[mimic.Headroom:])
	switch err {
	case nil, unix.EAGAIN, unix.ENOBUFS, unix.EMSGSIZE:
	default:
		// An ICMP error about an earlier packet is reported once, in place of
		// sending this one.
		_, err = unix.Write(c.send, frame[mimic.Headroom:])
	}
	if err == unix.EMSGSIZE {
		return ErrTooBig
	}
	return err
}

func (c *linuxConn) Recv(buf []byte) (Received, error) {
	var (
		n, oobn, flags int
		recvErr        error
	)
	err := c.raw.Read(func(fd uintptr) bool {
		for {
			n, oobn, flags, _, recvErr = unix.Recvmsg(int(fd), buf, c.oob, 0)
			if recvErr != unix.EINTR {
				return recvErr != unix.EAGAIN
			}
		}
	})
	if err != nil {
		return Received{}, err
	}
	if recvErr != nil {
		return Received{}, fmt.Errorf("%w: %w", ErrTransient, recvErr)
	}
	if flags&unix.MSG_TRUNC != 0 {
		return Received{}, mimic.ErrTruncated
	}
	return parseCapture(c.flow, buf[:n], c.oob[:oobn])
}

// parseCapture takes apart what a packet socket returns: a virtio header, the
// link layer header (whose length only the ancillary data tells: there is
// none on many cellular interfaces) and the packet.
func parseCapture(flow *mimic.Flow, data, oob []byte) (Received, error) {
	network := -1
	for len(oob) >= unix.CmsgLen(0) {
		header, body, rest, err := unix.ParseOneSocketControlMessage(oob)
		if err != nil {
			break
		}
		if header.Level == unix.SOL_PACKET && header.Type == unix.PACKET_AUXDATA && len(body) >= 20 {
			network = int(binary.NativeEndian.Uint16(body[14:])) // struct tpacket_auxdata, tp_net
		}
		oob = rest
	}
	if network < 0 || len(data) < vnetHeaderLen+network {
		return Received{}, mimic.ErrMalformed
	}
	tcp, err := flow.ParseIP(data[vnetHeaderLen+network:])
	if err != nil {
		return Received{}, err
	}
	r := Received{TCP: tcp, Verified: data[0]&(vnetNeedsSum|vnetSumValid) != 0}
	switch data[1] &^ vnetGSOECN {
	case vnetGSOTCPv4, vnetGSOTCPv6:
		r.SegmentSize = int(binary.NativeEndian.Uint16(data[4:]))
	}
	return r, nil
}

func (c *linuxConn) Close() error {
	if c.recv == nil {
		return nil
	}
	return c.recv.Close()
}

func (c *linuxConn) Release() error {
	var errs []error
	if err := c.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		errs = append(errs, err)
	}
	for _, fd := range []*int{&c.send, &c.hold} {
		if *fd >= 0 {
			errs = append(errs, unix.Close(*fd))
			*fd = -1
		}
	}
	return errors.Join(errs...)
}

// Inspect reports what this machine allows. It takes the resources of one
// connection for a moment and sends nothing.
func Inspect(options Options) []Check {
	backend, err := New(options)
	if err != nil {
		return []Check{{Name: "interface", Err: err}}
	}
	b := backend.(*linuxBackend)
	local, mtu, err := b.route()
	checks := []Check{{Name: "route", Err: err, Detail: fmt.Sprintf("from %v, MTU %d", local, mtu)}}
	if err != nil {
		return checks
	}
	conn, err := b.Open()
	checks = append(checks, Check{Name: "sockets", Err: err, Detail: "TCP_REPAIR, raw and packet sockets work"})
	if err == nil {
		checks = append(checks, Check{Name: "release", Err: conn.Release(), Detail: "everything given back"})
	}
	return checks
}

// RaiseBuffers enlarges the buffers of the local UDP socket and returns the
// sizes the system granted.
func RaiseBuffers(conn *net.UDPConn) (read, write int) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, 0
	}
	_ = raw.Control(func(fd uintptr) {
		setBuffer(int(fd), unix.SO_RCVBUFFORCE, unix.SO_RCVBUF)
		setBuffer(int(fd), unix.SO_SNDBUFFORCE, unix.SO_SNDBUF)
		read, _ = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF)
		write, _ = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_SNDBUF)
	})
	return read / 2, write / 2 // Linux reports twice the size
}

func setBuffer(fd, force, plain int) {
	if unix.SetsockoptInt(fd, unix.SOL_SOCKET, force, socketBuffer) != nil {
		_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, plain, socketBuffer)
	}
}

func dropAll(fd int) error {
	return attach(fd, []unix.SockFilter{{Code: unix.BPF_RET | unix.BPF_K}})
}

func attach(fd int, filter []unix.SockFilter) error {
	return unix.SetsockoptSockFprog(fd, unix.SOL_SOCKET, unix.SO_ATTACH_FILTER,
		&unix.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]})
}

// flowFilter accepts the peer's segments of one flow. Offsets count from the
// network header, wherever the link layer puts it.
func flowFilter(flow *mimic.Flow) []unix.SockFilter {
	const network = 0xfff00000 // SKF_NET_OFF
	var (
		filter []unix.SockFilter
		tests  []int
	)
	load := func(code uint16, k uint32) {
		filter = append(filter, unix.SockFilter{Code: code, K: k})
	}
	equal := func(k uint32) {
		tests = append(tests, len(filter))
		filter = append(filter, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: k})
	}
	const (
		absolute = unix.BPF_LD | unix.BPF_ABS
		indexed  = unix.BPF_LD | unix.BPF_IND | unix.BPF_H
	)
	address := func(offset uint32, addr netip.Addr) {
		for b := addr.AsSlice(); len(b) > 0; b = b[4:] {
			load(absolute|unix.BPF_W, network+offset)
			equal(binary.BigEndian.Uint32(b))
			offset += 4
		}
	}
	remote, local := flow.Remote, flow.Local
	if remote.Addr().Is4() {
		load(absolute|unix.BPF_B, network+9)
		equal(unix.IPPROTO_TCP)
		address(12, remote.Addr())
		address(16, local.Addr())
		load(absolute|unix.BPF_H, network+6)
		load(unix.BPF_ALU|unix.BPF_AND|unix.BPF_K, 0x1fff)
		equal(0) // later fragments have no ports
		load(unix.BPF_LDX|unix.BPF_B|unix.BPF_MSH, network)
		load(indexed, network)
		equal(uint32(remote.Port()))
		load(indexed, network+2)
		equal(uint32(local.Port()))
	} else {
		load(absolute|unix.BPF_B, network+6)
		equal(unix.IPPROTO_TCP)
		address(8, remote.Addr())
		address(24, local.Addr())
		load(absolute|unix.BPF_H, network+40)
		equal(uint32(remote.Port()))
		load(absolute|unix.BPF_H, network+42)
		equal(uint32(local.Port()))
	}
	filter = append(filter,
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: 0xffffffff},
		unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: 0})
	for _, i := range tests {
		filter[i].Jf = uint8(len(filter) - 1 - (i + 1))
	}
	return filter
}

func htons(v uint16) uint16 {
	var b [2]byte
	binary.BigEndian.PutUint16(b[:], v)
	return binary.NativeEndian.Uint16(b[:])
}

func sockaddr(a netip.AddrPort) unix.Sockaddr {
	if a.Addr().Is4() {
		return &unix.SockaddrInet4{Port: int(a.Port()), Addr: a.Addr().As4()}
	}
	return &unix.SockaddrInet6{Port: int(a.Port()), Addr: a.Addr().As16()}
}

func addrPort(sa unix.Sockaddr) netip.AddrPort {
	switch sa := sa.(type) {
	case *unix.SockaddrInet4:
		return netip.AddrPortFrom(netip.AddrFrom4(sa.Addr), uint16(sa.Port))
	case *unix.SockaddrInet6:
		return netip.AddrPortFrom(netip.AddrFrom16(sa.Addr), uint16(sa.Port))
	}
	return netip.AddrPort{}
}
