// Package mambo carries UDP datagrams in TCP-shaped segments, one by one, for
// networks that slow UDP down. It speaks the wire format of Mimic
// (github.com/hack3ric/mimic) as the side that connects, so the server runs
// the original. It is written from the observable behaviour of v0.7.2;
// docs/mambo-compat.md lists the sources.
//
// codec.go, ip.go and session.go do no I/O. conn.go makes a net.Conn of them
// and of a link, which is what each system offers to send and receive such
// segments without its own TCP stack interfering.
//
// Only Mimic's default options are spoken: no padding, scaled windows.
package mambo

import (
	"encoding/binary"
	"errors"
	"math/bits"
	"net/netip"
)

const (
	// HeaderLen is the TCP header of a data segment: data carries no options.
	HeaderLen = 20
	synLen    = HeaderLen + 12
	// shift is what a TCP header is longer than a UDP header. That many bytes
	// from the front of a datagram travel at its end instead, so that the
	// original can swap headers without moving the rest.
	shift = HeaderLen - 8

	// Headroom is what every frame leaves in front of the TCP header, enough
	// for an IPv6 header, so that a backend can add one in place.
	Headroom = 40
	// DatagramOffset is where Encode expects the datagram in a frame.
	DatagramOffset = Headroom + HeaderLen - shift
	// FrameOverhead is the room a frame needs besides its datagram.
	FrameOverhead = Headroom + HeaderLen

	protocolTCP = 6
)

const (
	FIN uint8 = 1 << iota
	SYN
	RST
	PSH
	ACK
)

var (
	ErrMalformed = errors.New("malformed segment")
	ErrTruncated = errors.New("truncated packet")
	ErrFragment  = errors.New("IP fragment")
	ErrForeign   = errors.New("packet of another flow")
)

// Header holds the TCP header fields that vary.
type Header struct {
	Seq, Ack uint32
	Flags    uint8
	Window   uint16
}

// Control is a segment without a datagram. MSS is set on a SYN only. Probe
// adds the one byte that asks the peer for a window update.
type Control struct {
	Header
	MSS   uint16
	Probe bool
}

// Flow is the pair of outer endpoints of one connection.
type Flow struct {
	Local, Remote netip.AddrPort
	pseudo        uint64
}

func NewFlow(local, remote netip.AddrPort) (*Flow, error) {
	if !local.IsValid() || !remote.IsValid() || local.Addr().Is4() != remote.Addr().Is4() {
		return nil, errors.New("the endpoints of a flow need one address family")
	}
	f := &Flow{Local: local, Remote: remote}
	f.pseudo = sum(local.Addr().AsSlice(), protocolTCP)
	f.pseudo = uint64(fold(sum(remote.Addr().AsSlice(), f.pseudo)))
	return f, nil
}

// IPHeaderLen is the length of the IP header in front of each segment.
func (f *Flow) IPHeaderLen() int {
	if f.Remote.Addr().Is4() {
		return 20
	}
	return 40
}

// MaxDatagram is the longest datagram that fits in one packet of mtu bytes.
func (f *Flow) MaxDatagram(mtu int) int { return mtu - f.IPHeaderLen() - HeaderLen }

// Encode turns the n-byte datagram at frame[DatagramOffset:] into a data
// segment, in place, and returns the frame up to its end. The frame needs a
// capacity of FrameOverhead+n.
func (f *Flow) Encode(frame []byte, n int, h Header) []byte {
	frame = frame[:FrameOverhead+n]
	k := min(shift, n)
	copy(frame[len(frame)-k:], frame[DatagramOffset:DatagramOffset+k])
	h.Flags = ACK
	if n < 2 {
		// tells a datagram this short from a control segment
		h.Flags |= PSH
	}
	f.finish(frame[Headroom:], h, HeaderLen)
	return frame
}

// EncodeControl writes a control segment into frame, which needs a capacity
// of FrameOverhead+12.
func (f *Flow) EncodeControl(frame []byte, c Control) []byte {
	header := HeaderLen
	if c.Flags&SYN != 0 {
		header = synLen
	}
	frame = frame[:Headroom+header]
	if c.Probe {
		frame = append(frame, 0)
	}
	if c.Flags&SYN != 0 {
		options := frame[Headroom+HeaderLen:]
		copy(options, []byte{
			2, 4, byte(c.MSS >> 8), byte(c.MSS), // maximum segment size
			1, 3, 3, windowScale,
			1, 1, 4, 2, // SACK permitted
		})
	}
	f.finish(frame[Headroom:], c.Header, header)
	return frame
}

func (f *Flow) finish(tcp []byte, h Header, headerLen int) {
	binary.BigEndian.PutUint16(tcp[0:], f.Local.Port())
	binary.BigEndian.PutUint16(tcp[2:], f.Remote.Port())
	binary.BigEndian.PutUint32(tcp[4:], h.Seq)
	binary.BigEndian.PutUint32(tcp[8:], h.Ack)
	tcp[12] = byte(headerLen / 4 << 4)
	tcp[13] = h.Flags
	binary.BigEndian.PutUint16(tcp[14:], h.Window)
	binary.BigEndian.PutUint32(tcp[16:], 0) // checksum, urgent pointer
	binary.BigEndian.PutUint16(tcp[16:], ^fold(sum(tcp, f.pseudo+uint64(len(tcp)))))
}

// Verify reports whether the checksum of a received TCP segment is right.
func (f *Flow) Verify(tcp []byte) bool {
	return fold(sum(tcp, f.pseudo+uint64(len(tcp)))) == 0xffff
}

// Segment is a received TCP segment. It refers to the buffer it was parsed
// from.
type Segment struct {
	Header
	SrcPort, DstPort uint16
	WindowScale      uint8 // of a SYN
	tcp              []byte
	offset           int // of the payload in tcp
}

// Parse reads the TCP segment that fills tcp.
func Parse(tcp []byte) (Segment, error) {
	if len(tcp) < HeaderLen {
		return Segment{}, ErrTruncated
	}
	offset := int(tcp[12]>>4) * 4
	if offset < HeaderLen {
		return Segment{}, ErrMalformed
	}
	if offset > len(tcp) {
		return Segment{}, ErrTruncated
	}
	s := Segment{
		Header: Header{
			Seq:    binary.BigEndian.Uint32(tcp[4:]),
			Ack:    binary.BigEndian.Uint32(tcp[8:]),
			Flags:  tcp[13] & 0x1f,
			Window: binary.BigEndian.Uint16(tcp[14:]),
		},
		SrcPort: binary.BigEndian.Uint16(tcp[0:]),
		DstPort: binary.BigEndian.Uint16(tcp[2:]),
		tcp:     tcp,
		offset:  offset,
	}
	if s.Flags&SYN != 0 {
		return s, s.parseOptions(tcp[HeaderLen:offset])
	}
	return s, nil
}

func (s *Segment) parseOptions(options []byte) error {
	for len(options) > 0 {
		switch options[0] {
		case 0:
			return nil
		case 1:
			options = options[1:]
			continue
		}
		if len(options) < 2 || options[1] < 2 || int(options[1]) > len(options) {
			return ErrMalformed
		}
		if options[0] == 3 {
			if options[1] != 3 || options[2] > 14 {
				return ErrMalformed
			}
			s.WindowScale = options[2]
		}
		options = options[options[1]:]
	}
	return nil
}

// Len is the length of the payload.
func (s *Segment) Len() int { return len(s.tcp) - s.offset }

// Cut splits off the first segment of several the system has merged, given
// the payload length of each but the last (0: not merged). It reports whether
// s still holds more. The parts must be used in order: Datagram writes over
// the end of the part before.
func (s *Segment) Cut(size int) (first Segment, more bool) {
	first = *s
	if size <= 0 || s.Len() <= size {
		return first, false
	}
	end := s.offset + size
	first.tcp = s.tcp[:end]
	first.Flags &^= PSH | FIN // the merged header shows them for the last part
	s.offset = end
	s.Seq += uint32(size)
	return first, true
}

// Datagram restores the datagram of a data segment, in place.
func (s *Segment) Datagram() []byte {
	n := s.Len()
	k := min(shift, n)
	start := s.offset - k
	copy(s.tcp[start:s.offset], s.tcp[len(s.tcp)-k:])
	return s.tcp[start : start+n]
}

// sum adds b to a one's complement sum. Only the last block given may have
// an odd length.
func sum(b []byte, acc uint64) uint64 {
	var carry uint64
	for len(b) >= 8 {
		acc, carry = bits.Add64(acc, binary.BigEndian.Uint64(b), 0)
		acc += carry
		b = b[8:]
	}
	var tail [8]byte
	if len(b) > 0 {
		copy(tail[:], b)
		acc, carry = bits.Add64(acc, binary.BigEndian.Uint64(tail[:]), 0)
		acc += carry
	}
	return acc
}

func fold(acc uint64) uint16 {
	for acc > 0xffff {
		acc = acc>>16 + acc&0xffff
	}
	return uint16(acc)
}
