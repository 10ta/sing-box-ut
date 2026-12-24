package manbo

// Linux. Nothing here touches firewall rules, routes or other global state,
// and the kernel takes everything back when the process ends, however it ends.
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
	"net"
	"net/netip"
	"os"
	"syscall"
	"time"

	"github.com/sagernet/sing-box/common/tlsspoof"
	"github.com/sagernet/sing/common/control"
	E "github.com/sagernet/sing/common/exceptions"

	"golang.org/x/sys/unix"
)

const (
	vnetHeaderLen = 10
	vnetNeedsSum  = 1 // checksum left to do: the packet never left the machine, or was merged
	vnetSumValid  = 2 // checked by the network card
	vnetGSOTCPv4  = 1
	vnetGSOTCPv6  = 4
	vnetGSOECN    = 0x80
)

type linuxLink struct {
	flow     *Flow
	pathMTU  int
	family   int
	device   int // index of the interface, if the route is bound to one
	reserved int
	sender   int
	receiver *os.File
	raw      syscall.RawConn
	oob      []byte
}

func openLink(options Options) (_ link, err error) {
	l := &linuxLink{pathMTU: options.MTU, family: unix.AF_INET6, reserved: -1, sender: -1, oob: make([]byte, unix.CmsgSpace(20))}
	if options.Remote.Addr().Is4() {
		l.family = unix.AF_INET
	}
	defer func() {
		if err != nil {
			l.close()
		}
	}()
	err = control.Raw(options.Route, func(fd uintptr) error { return l.open(options, int(fd)) })
	if err != nil {
		if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
			return nil, E.Cause(err, "manbo: needs root, or CAP_NET_RAW and CAP_NET_ADMIN")
		}
		return nil, E.Cause(err, "manbo")
	}
	return l, nil
}

func (l *linuxLink) open(options Options, route int) error {
	level, option := unix.IPPROTO_IPV6, unix.IPV6_MTU
	if l.family == unix.AF_INET {
		level, option = unix.IPPROTO_IP, unix.IP_MTU
	}
	if mtu, err := unix.GetsockoptInt(route, level, option); err == nil && mtu > 0 {
		l.pathMTU = mtu
	}
	if device, err := unix.GetsockoptString(route, unix.SOL_SOCKET, unix.SO_BINDTODEVICE); err == nil && device != "" {
		if iface, err := net.InterfaceByName(device); err == nil {
			l.device = iface.Index
		}
	}
	if err := l.reserve(options, route); err != nil {
		return E.Cause(err, "reserve a TCP port")
	}
	if err := l.openReceiver(); err != nil {
		return E.Cause(err, "open a packet socket")
	}
	if err := l.openSender(route); err != nil {
		return E.Cause(err, "open a raw socket")
	}
	return nil
}

func (l *linuxLink) reserve(options Options, route int) (err error) {
	if l.reserved, err = unix.Socket(l.family, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0); err != nil {
		return err
	}
	if err = dropAll(l.reserved); err != nil {
		return err
	}
	// Bind first: repair mode would share a port others have bound.
	if err = tlsspoof.InheritRouting(l.reserved, route, netip.AddrPortFrom(options.Local, 0)); err != nil {
		return err
	}
	if err = unix.SetsockoptInt(l.reserved, unix.IPPROTO_TCP, unix.TCP_REPAIR, unix.TCP_REPAIR_ON); err != nil {
		return E.Cause(err, "TCP_REPAIR")
	}
	if err = unix.Connect(l.reserved, sockaddr(options.Remote)); err != nil {
		return err
	}
	name, err := unix.Getsockname(l.reserved)
	if err != nil {
		return err
	}
	l.flow, err = NewFlow(addrPort(name), options.Remote)
	return err
}

func (l *linuxLink) openSender(route int) (err error) {
	if l.sender, err = unix.Socket(l.family, unix.SOCK_RAW|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, unix.IPPROTO_TCP); err != nil {
		return err
	}
	// a raw TCP socket is also given a copy of what comes in
	if err = dropAll(l.sender); err != nil {
		return err
	}
	if l.family == unix.AF_INET {
		err = unix.SetsockoptInt(l.sender, unix.IPPROTO_IP, unix.IP_MTU_DISCOVER, unix.IP_PMTUDISC_DO)
	} else {
		err = unix.SetsockoptInt(l.sender, unix.IPPROTO_IPV6, unix.IPV6_MTU_DISCOVER, unix.IPV6_PMTUDISC_DO)
	}
	if err != nil {
		return err
	}
	setBuffer(l.sender, unix.SO_SNDBUFFORCE, unix.SO_SNDBUF)
	if err = tlsspoof.InheritRouting(l.sender, route, l.flow.Local); err != nil {
		return err
	}
	return unix.Connect(l.sender, sockaddr(netip.AddrPortFrom(l.flow.Remote.Addr(), 0)))
}

func (l *linuxLink) openReceiver() error {
	// protocol 0: receives nothing until the filter is in place and it is bound
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_RAW|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	if err = attach(fd, flowFilter(l.flow)); err == nil {
		err = unix.SetsockoptInt(fd, unix.SOL_PACKET, unix.PACKET_VNET_HDR, 1)
	}
	if err == nil {
		err = unix.SetsockoptInt(fd, unix.SOL_PACKET, unix.PACKET_AUXDATA, 1)
	}
	if err == nil {
		setBuffer(fd, unix.SO_RCVBUFFORCE, unix.SO_RCVBUF)
		protocol := uint16(unix.ETH_P_IP)
		if l.family == unix.AF_INET6 {
			protocol = unix.ETH_P_IPV6
		}
		err = unix.Bind(fd, &unix.SockaddrLinklayer{Protocol: htons(protocol), Ifindex: l.device})
	}
	if err != nil {
		unix.Close(fd)
		return err
	}
	l.receiver = os.NewFile(uintptr(fd), "manbo")
	l.raw, err = l.receiver.SyscallConn()
	return err
}

func (l *linuxLink) local() netip.AddrPort { return l.flow.Local }
func (l *linuxLink) mtu() int              { return l.pathMTU }

func (l *linuxLink) send(frame []byte) error {
	_, err := unix.Write(l.sender, frame[Headroom:])
	switch err {
	case nil, unix.EAGAIN, unix.ENOBUFS, unix.EMSGSIZE:
	default:
		// An ICMP error about an earlier packet is reported once, in place of
		// sending this one.
		_, err = unix.Write(l.sender, frame[Headroom:])
	}
	if err == unix.EMSGSIZE {
		return errTooBig
	}
	return err
}

func (l *linuxLink) receive(handle func(received)) error {
	buffer := make([]byte, 64<<10+256) // the largest packet, and the headers before it
	for {
		var (
			n, oobn, flags int
			recvErr        error
		)
		err := l.raw.Read(func(fd uintptr) bool {
			for {
				n, oobn, flags, _, recvErr = unix.Recvmsg(int(fd), buffer, l.oob, 0)
				if recvErr != unix.EINTR {
					return recvErr != unix.EAGAIN
				}
			}
		})
		if err != nil {
			return err // closed
		}
		if recvErr != nil {
			// the interface went down, for one: it may come back
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if flags&unix.MSG_TRUNC != 0 {
			continue
		}
		if r, err := parseCapture(l.flow, buffer[:n], l.oob[:oobn]); err == nil {
			handle(r)
		}
	}
}

// parseCapture takes apart what a packet socket returns: a virtio header, the
// link layer header (whose length only the ancillary data tells: there is
// none on many cellular interfaces) and the packet.
func parseCapture(flow *Flow, data, oob []byte) (received, error) {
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
		return received{}, ErrMalformed
	}
	tcp, err := flow.ParseIP(data[vnetHeaderLen+network:])
	if err != nil {
		return received{}, err
	}
	r := received{tcp: tcp, verified: data[0]&(vnetNeedsSum|vnetSumValid) != 0}
	switch data[1] &^ vnetGSOECN {
	case vnetGSOTCPv4, vnetGSOTCPv6:
		r.segmentSize = int(binary.NativeEndian.Uint16(data[4:]))
	}
	return r, nil
}

func (l *linuxLink) close() error {
	var errs []error
	if l.receiver != nil {
		errs = append(errs, l.receiver.Close())
	}
	for _, fd := range []int{l.sender, l.reserved} {
		if fd >= 0 {
			errs = append(errs, unix.Close(fd))
		}
	}
	return E.Errors(errs...)
}

// clock keeps running while the machine sleeps, unlike Go's on Linux.
func clock() func() time.Duration {
	return func() time.Duration {
		var ts unix.Timespec
		_ = unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts)
		return time.Duration(ts.Nano())
	}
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
func flowFilter(flow *Flow) []unix.SockFilter {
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
