// Package mimictest models the side of Mimic that accepts connections, for
// tests without a network. It is written from Mimic's sources and shares no
// code with package mimic, so that the two cannot be wrong in the same way
// unnoticed. It is not evidence of interoperability: test/mambo/interop.py runs the
// original.
package mimictest

import "net/netip"

const (
	fin, syn, rst, psh, ack = 1, 2, 4, 8, 16

	defaultWindow = 0x3400000
)

// Wire is a decoded segment, built and read byte by byte.
type Wire struct {
	Src, Dst netip.AddrPort
	Seq, Ack uint32
	Flags    byte
	Window   uint16
	Options  []byte
	Payload  []byte
}

func checksum(src, dst netip.Addr, segment []byte) uint16 {
	data := append(append([]byte{}, src.AsSlice()...), dst.AsSlice()...)
	data = append(data, 0, 6, byte(len(segment)>>8), byte(len(segment)))
	data = append(data, segment...)
	if len(data)%2 == 1 {
		data = append(data, 0)
	}
	total := 0
	for i := 0; i < len(data); i += 2 {
		total += int(data[i])<<8 | int(data[i+1])
	}
	for total > 0xffff {
		total = total%0x10000 + total/0x10000
	}
	return ^uint16(total)
}

// Bytes returns the TCP segment.
func (w Wire) Bytes() []byte {
	b := []byte{
		byte(w.Src.Port() >> 8), byte(w.Src.Port()), byte(w.Dst.Port() >> 8), byte(w.Dst.Port()),
		byte(w.Seq >> 24), byte(w.Seq >> 16), byte(w.Seq >> 8), byte(w.Seq),
		byte(w.Ack >> 24), byte(w.Ack >> 16), byte(w.Ack >> 8), byte(w.Ack),
		byte((20 + len(w.Options)) / 4 * 16), w.Flags, byte(w.Window >> 8), byte(w.Window),
		0, 0, 0, 0,
	}
	b = append(append(b, w.Options...), w.Payload...)
	c := checksum(w.Src.Addr(), w.Dst.Addr(), b)
	b[16], b[17] = byte(c>>8), byte(c)
	return b
}

// Read decodes a segment. ok is false if its checksum is wrong.
func Read(src, dst netip.Addr, b []byte) (w Wire, ok bool) {
	if checksum(src, dst, b) != 0 {
		return w, false
	}
	be32 := func(i int) uint32 {
		return uint32(b[i])<<24 | uint32(b[i+1])<<16 | uint32(b[i+2])<<8 | uint32(b[i+3])
	}
	header := int(b[12]>>4) * 4
	return Wire{
		Src: netip.AddrPortFrom(src, uint16(b[0])<<8|uint16(b[1])),
		Dst: netip.AddrPortFrom(dst, uint16(b[2])<<8|uint16(b[3])),
		Seq: be32(4), Ack: be32(8), Flags: b[13],
		Window:  uint16(b[14])<<8 | uint16(b[15]),
		Options: append([]byte(nil), b[20:header]...),
		Payload: append([]byte(nil), b[header:]...),
	}, true
}

// Mangle is what Mimic does to a datagram: the first 12 bytes go to the end.
func Mangle(datagram []byte) []byte {
	if len(datagram) <= 12 {
		return append([]byte{}, datagram...)
	}
	return append(append([]byte{}, datagram[12:]...), datagram[:12]...)
}

// Restore undoes Mangle.
func Restore(payload []byte) []byte {
	if len(payload) <= 12 {
		return append([]byte{}, payload...)
	}
	cut := len(payload) - 12
	return append(append([]byte{}, payload[cut:]...), payload[:cut]...)
}

// Peer is one connection of the accepting side.
type Peer struct {
	Local, Remote netip.AddrPort
	State         string // "", "syn-received" or "established"
	Seq, Ack      uint32
	Window        int
	PeerWindow    int
	scale         uint8
	KeepaliveSent bool
}

func NewPeer(local, remote netip.AddrPort) *Peer {
	return &Peer{Local: local, Remote: remote, Window: 0xffff}
}

func (p *Peer) wire(flags byte, seq, ackSeq uint32, window int, payload []byte) []byte {
	w := Wire{Src: p.Local, Dst: p.Remote, Seq: seq, Ack: ackSeq, Flags: flags, Payload: payload}
	if flags&syn != 0 {
		w.Window = uint16(min(window, 0xffff))
		w.Options = []byte{2, 4, 5, 180, 1, 3, 3, 12, 1, 1, 4, 2}
	} else {
		w.Window = uint16(window >> 12)
	}
	return w.Bytes()
}

func (p *Peer) reset() { *p = Peer{Local: p.Local, Remote: p.Remote, Window: defaultWindow} }

// Receive handles a segment: the replies to send, and the datagram it holds
// (nil if none, as opposed to an empty one).
func (p *Peer) Receive(b []byte) (replies [][]byte, datagram []byte) {
	w, ok := Read(p.Remote.Addr(), p.Local.Addr(), b)
	if !ok {
		panic("mimictest: bad checksum")
	}
	n := len(w.Payload)
	if w.Flags&(rst|fin) != 0 {
		p.reset()
		return nil, nil
	}
	refuse := func() ([][]byte, []byte) {
		p.reset()
		return [][]byte{p.wire(rst, 0, 0, 0, nil)}, nil
	}
	if p.Ack == 0 || int32(w.Seq-p.Ack) >= 0 {
		p.PeerWindow = int(w.Window) << p.scale
	}
	switch p.State {
	case "":
		if w.Flags&syn == 0 || w.Flags&ack != 0 {
			return [][]byte{p.wire(rst, w.Ack, 0, 0, nil)}, nil
		}
		p.State = "syn-received"
		p.Seq = 0xfffffff0 // wraps soon
		p.Ack = w.Seq + 1
		p.scale = w.Options[7]
		p.Seq++
		return [][]byte{p.wire(syn|ack, p.Seq-1, p.Ack, p.Window, nil)}, nil
	case "syn-received":
		if w.Flags&syn != 0 {
			if w.Seq+1 != p.Ack {
				return refuse()
			}
			p.Seq++
			return [][]byte{p.wire(syn|ack, p.Seq-1, p.Ack, p.Window, nil)}, nil
		}
		p.State = "established"
		p.Ack = w.Seq + uint32(n)
		return nil, nil // whatever it held is lost
	}
	switch {
	case w.Flags&syn != 0:
		return refuse()
	case w.Seq == p.Ack-1 && n < 2:
		return [][]byte{p.wire(ack, p.Seq, p.Ack, p.Window, nil)}, nil
	case p.KeepaliveSent && n == 0:
		p.KeepaliveSent = false
		return nil, nil
	case w.Flags&psh == 0 && n == 1:
		p.Ack = w.Seq + 1
		p.Window = defaultWindow
		return [][]byte{p.wire(ack, p.Seq, p.Ack, p.Window, nil)}, nil
	case w.Flags&psh == 0 && n == 0:
		return nil, nil
	}
	p.Ack = w.Seq + uint32(n)
	if p.Window <= defaultWindow/4 {
		p.Window = defaultWindow
		replies = append(replies, p.wire(ack, p.Seq, p.Ack, p.Window, nil))
	}
	p.Window -= n
	return replies, Restore(w.Payload)
}

// Send returns the segment for a datagram on an established connection.
func (p *Peer) Send(datagram []byte) []byte {
	flags := byte(ack)
	if len(datagram) < 2 {
		flags |= psh
	}
	b := p.wire(flags, p.Seq, p.Ack, p.Window, Mangle(datagram))
	p.Seq += uint32(len(datagram))
	p.PeerWindow -= len(datagram)
	return b
}

// Probe returns a window probe, Keepalive a keepalive.
func (p *Peer) Probe() []byte {
	p.Seq++
	return p.wire(ack, p.Seq-1, p.Ack, p.Window, []byte{0})
}

func (p *Peer) Keepalive() []byte {
	p.KeepaliveSent = true
	return p.wire(ack, p.Seq-1, p.Ack, p.Window, nil)
}
