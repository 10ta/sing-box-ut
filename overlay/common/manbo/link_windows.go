//go:build windows && (amd64 || 386)

package manbo

// Windows, through sing-box's own WinDivert: the driver hands over the packets
// that match a filter before the system's TCP stack sees them, and sends
// ours. The filter names both endpoints of one connection, so no other
// traffic is held up. A bound TCP socket that never listens reserves the port.
//
// Outgoing packets take the interface that has their source address, as those
// of the bridge outbound do; nothing in them names it.

import (
	"errors"
	"net/netip"
	"time"

	"github.com/sagernet/sing-box/common/windivert"
	"github.com/sagernet/sing-tun/gtcpip/header"
	E "github.com/sagernet/sing/common/exceptions"

	"golang.org/x/sys/windows"
)

const (
	// receiveBuffer takes several packets of one call, as in the bridge.
	receiveBuffer = 256 << 10

	// SO_EXCLUSIVEADDRUSE is ~SO_REUSEADDR
	exclusiveAddress = -5
)

type windowsLink struct {
	flow     *Flow
	pathMTU  int
	reserved windows.Handle
	// One handle cannot send and receive at the same time.
	sender   *windivert.Handle
	receiver *windivert.Handle
	address  windivert.Address // of outgoing packets
	id       uint16
	closing  chan struct{}
}

func openLink(options Options) (_ link, err error) {
	if options.Local.IsLoopback() {
		return nil, E.New("manbo: WinDivert does not see incoming loopback traffic")
	}
	l := &windowsLink{pathMTU: options.MTU, reserved: windows.InvalidHandle, closing: make(chan struct{})}
	defer func() {
		if err != nil {
			l.close()
		}
	}()
	local, err := l.reserve(options.Local)
	if err != nil {
		return nil, E.Cause(err, "manbo: reserve a TCP port")
	}
	if l.flow, err = NewFlow(local, options.Remote); err != nil {
		return nil, err
	}
	filter, err := windivert.InboundTCP(options.Remote, local)
	if err != nil {
		return nil, err
	}
	if l.receiver, err = windivert.Open(filter, windivert.LayerNetwork, 0, 0); err != nil {
		return nil, divertError(err)
	}
	if l.sender, err = windivert.Open(nil, windivert.LayerNetwork, 0, windivert.FlagSendOnly); err != nil {
		return nil, divertError(err)
	}
	l.address.SetOutbound(true)
	l.address.SetIPv6(options.Remote.Addr().Is6())
	l.address.SetIPChecksum(true)
	l.address.SetTCPChecksum(true)
	return l, nil
}

func divertError(err error) error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return E.Cause(err, "manbo: needs administrator rights")
	}
	return E.Cause(err, "manbo: open WinDivert")
}

func (l *windowsLink) reserve(local netip.Addr) (netip.AddrPort, error) {
	family := windows.AF_INET6
	if local.Is4() {
		family = windows.AF_INET
	}
	var err error
	l.reserved, err = windows.Socket(family, windows.SOCK_STREAM, windows.IPPROTO_TCP)
	if err != nil {
		return netip.AddrPort{}, err
	}
	err = windows.SetsockoptInt(l.reserved, windows.SOL_SOCKET, exclusiveAddress, 1)
	if err != nil {
		return netip.AddrPort{}, err
	}
	if local.Is4() {
		err = windows.Bind(l.reserved, &windows.SockaddrInet4{Addr: local.As4()})
	} else {
		err = windows.Bind(l.reserved, &windows.SockaddrInet6{Addr: local.As16()})
	}
	if err != nil {
		return netip.AddrPort{}, err
	}
	name, err := windows.Getsockname(l.reserved)
	if err != nil {
		return netip.AddrPort{}, err
	}
	switch name := name.(type) {
	case *windows.SockaddrInet4:
		return netip.AddrPortFrom(local, uint16(name.Port)), nil
	case *windows.SockaddrInet6:
		return netip.AddrPortFrom(local, uint16(name.Port)), nil
	}
	return netip.AddrPort{}, E.New("unexpected address")
}

func (l *windowsLink) local() netip.AddrPort { return l.flow.Local }
func (l *windowsLink) mtu() int              { return l.pathMTU }

func (l *windowsLink) send(frame []byte) error {
	l.id++
	packet := l.flow.PutIP(frame, l.id)
	if len(packet) > l.pathMTU {
		return errTooBig
	}
	_, err := l.sender.Send(packet, &l.address)
	return err
}

func (l *windowsLink) receive(handle func(received)) error {
	buffer := make([]byte, receiveBuffer)
	delay := 10 * time.Millisecond
	for {
		n, _, err := l.receiver.RecvBatch(buffer)
		if err != nil {
			select {
			case <-l.closing:
				return nil
			default:
			}
			if errors.Is(err, windows.ERROR_OPERATION_ABORTED) || errors.Is(err, windows.ERROR_NO_DATA) || errors.Is(err, windows.ERROR_INVALID_HANDLE) {
				return err
			}
			select {
			case <-l.closing:
				return nil
			case <-time.After(delay):
			}
			delay = min(delay*2, time.Second)
			continue
		}
		delay = 10 * time.Millisecond
		for packets := buffer[:n]; len(packets) > 0; {
			length := packetLength(packets)
			if length <= 0 || length > len(packets) {
				break
			}
			tcp, err := l.flow.ParseIP(packets[:length])
			packets = packets[length:]
			if err == nil {
				handle(received{tcp: tcp})
			}
		}
	}
}

// packetLength is the length of the first of several IP packets in a row.
func packetLength(packets []byte) int {
	switch {
	case header.IPVersion(packets) == header.IPv4Version && len(packets) >= header.IPv4MinimumSize:
		return int(header.IPv4(packets).TotalLength())
	case header.IPVersion(packets) == header.IPv6Version && len(packets) >= header.IPv6MinimumSize:
		return header.IPv6MinimumSize + int(header.IPv6(packets).PayloadLength())
	}
	return 0
}

func (l *windowsLink) close() error {
	close(l.closing)
	var errs []error
	if l.receiver != nil {
		errs = append(errs, l.receiver.Close())
	}
	if l.sender != nil {
		errs = append(errs, l.sender.Close())
	}
	if l.reserved != windows.InvalidHandle {
		errs = append(errs, windows.Closesocket(l.reserved))
	}
	return E.Errors(errs...)
}

// clock relies on Go's monotonic clock, which on Windows includes sleep.
func clock() func() time.Duration {
	started := time.Now()
	return func() time.Duration { return time.Since(started) }
}
