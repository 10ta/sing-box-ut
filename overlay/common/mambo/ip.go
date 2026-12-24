package mambo

import (
	"encoding/binary"
	"net/netip"
)

// ParseIP checks the IP packet a backend received and returns its TCP
// segment. Anything but a whole packet of this flow is an error: a truncated
// or fragmented packet must not pass for a datagram.
func (f *Flow) ParseIP(packet []byte) ([]byte, error) {
	if len(packet) < 20 {
		return nil, ErrTruncated
	}
	var (
		tcp      []byte
		src, dst netip.Addr
	)
	switch packet[0] >> 4 {
	case 4:
		header := int(packet[0]&0xf) * 4
		total := int(binary.BigEndian.Uint16(packet[2:]))
		if header < 20 || total < header {
			return nil, ErrMalformed
		}
		if total > len(packet) {
			return nil, ErrTruncated
		}
		if binary.BigEndian.Uint16(packet[6:])&0x3fff != 0 {
			return nil, ErrFragment
		}
		if packet[9] != protocolTCP {
			return nil, ErrForeign
		}
		if fold(sum(packet[:header], 0)) != 0xffff {
			return nil, ErrMalformed
		}
		src = netip.AddrFrom4([4]byte(packet[12:16]))
		dst = netip.AddrFrom4([4]byte(packet[16:20]))
		tcp = packet[header:total]
	case 6:
		if len(packet) < 40 {
			return nil, ErrTruncated
		}
		total := 40 + int(binary.BigEndian.Uint16(packet[4:]))
		if total > len(packet) {
			return nil, ErrTruncated
		}
		switch packet[6] {
		case protocolTCP:
		case 44:
			return nil, ErrFragment
		default: // other extension headers are not expected from Mimic
			return nil, ErrForeign
		}
		src = netip.AddrFrom16([16]byte(packet[8:24]))
		dst = netip.AddrFrom16([16]byte(packet[24:40]))
		tcp = packet[40:total]
	default:
		return nil, ErrMalformed
	}
	if len(tcp) < HeaderLen {
		return nil, ErrTruncated
	}
	if src != f.Remote.Addr() || dst != f.Local.Addr() ||
		binary.BigEndian.Uint16(tcp[0:]) != f.Remote.Port() ||
		binary.BigEndian.Uint16(tcp[2:]) != f.Local.Port() {
		return nil, ErrForeign
	}
	return tcp, nil
}

// PutIP writes the IP header of an outgoing segment into the headroom of its
// frame and returns the packet. The packet must not be fragmented on its way.
func (f *Flow) PutIP(frame []byte, id uint16) []byte {
	packet := frame[Headroom-f.IPHeaderLen():]
	tcpLen := len(frame) - Headroom
	src, dst := f.Local.Addr(), f.Remote.Addr()
	if src.Is4() {
		clear(packet[:20])
		packet[0] = 0x45
		binary.BigEndian.PutUint16(packet[2:], uint16(20+tcpLen))
		binary.BigEndian.PutUint16(packet[4:], id)
		packet[6] = 0x40 // don't fragment
		packet[8] = 64
		packet[9] = protocolTCP
		copy(packet[12:], src.AsSlice())
		copy(packet[16:], dst.AsSlice())
		binary.BigEndian.PutUint16(packet[10:], ^fold(sum(packet[:20], 0)))
		return packet
	}
	clear(packet[:8])
	packet[0] = 0x60
	binary.BigEndian.PutUint16(packet[4:], uint16(tcpLen))
	packet[6] = protocolTCP
	packet[7] = 64
	copy(packet[8:], src.AsSlice())
	copy(packet[24:], dst.AsSlice())
	return packet
}
