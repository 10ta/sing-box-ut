package hachimi

// Meow FEC (experimental, "fec": true in obfs on both ends): a layer between
// QUIC and the socket that sends each QUIC packet as a source of a
// generation and, when the generation closes, repairs that let the far end
// rebuild lost packets without a round trip (package fec). It does the Meow
// encryption itself, so QUIC runs without a PacketCodec on top of it.
//
// Frames, inside the Meow AEAD:
//
//	source: 0x01 | generation u32 | index u8 | QUIC packet
//	repair: 0x02 | generation u32 | k u8 | seed u16 | coded symbol
//
// A generation closes at fecMaxSources sources or after fecQuiet without a
// packet to send; it is then sent the repairs that make it whole with
// probability fecTarget at an assumed loss of fecLoss (fecTargetSmall for a
// generation of at most fecSmall bytes: a request).
//
// Known gaps of this first version (see protocol/NOTES.md):
//   - fixed fecLoss: the receiver does not report the loss it sees, so a
//     clean path pays for repairs it does not need;
//   - repairs bypass the congestion controller and max_mbps;
//   - QUIC still declares a rebuilt packet lost when three later ones are
//     acknowledged first, and retransmits it;
//   - no path selection, port hopping or adaptive MTU with fec;
//   - generation numbers do not wrap; one sequence per peer address.

import (
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	"github.com/sagernet/sing-box/transport/hachimi/fec"
)

const (
	fecSourceFrame  = 0x01
	fecRepairFrame  = 0x02
	fecSourceHeader = 1 + 4 + 1
	fecRepairHeader = 1 + 4 + 1 + 2
	// The largest QUIC packet: its repair symbol (2-byte length prefix) and
	// the repair header fit Meow's inner limit.
	fecMaxPacket   = meowMaxPacket - fecRepairHeader - 2
	fecMaxSources  = 64
	fecQuiet       = 2 * time.Millisecond
	fecLoss        = 0.15
	fecTarget      = 0.97
	fecTargetSmall = 0.999
	fecSmall       = 512
	// Generations a receiver keeps per peer: a source or repair of an older
	// one is still delivered or dropped, but not decoded.
	fecKeepGenerations = 16
	fecPeerIdle        = 2 * time.Minute
)

var errFECPacketSize = errors.New("meow fec: QUIC packet too large")

func configureMeowFEC(config *quic.Config, cc *congestion.Options) {
	cc.DatagramOverhead = meowOverhead + fecSourceHeader
	config.InitialPacketSize = fecMaxPacket
	config.DisablePathMTUDiscovery = true
}

// FECStats counts one end's frames.
type FECStats struct {
	SourcesSent, RepairsSent, SourcesReceived, RepairsReceived, Rebuilt, Generations atomic.Uint64
}

func (s *FECStats) String() string {
	return "fec sent " + itoa(s.SourcesSent.Load()) + " sources " + itoa(s.RepairsSent.Load()) + " repairs in " + itoa(s.Generations.Load()) +
		" generations, received " + itoa(s.SourcesReceived.Load()) + " sources " + itoa(s.RepairsReceived.Load()) + " repairs, rebuilt " + itoa(s.Rebuilt.Load())
}

func itoa(v uint64) string {
	var b [20]byte
	i := len(b)
	for {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
		if v == 0 {
			return string(b[i:])
		}
	}
}

// fecSender groups one peer's packets into generations.
type fecSender struct {
	write func(frame []byte) error // encrypts and sends one frame
	stats *FECStats

	mu      sync.Mutex
	gen     uint32
	sources [][]byte
	bytes   int
	timer   *time.Timer
	closed  bool
}

func newFECSender(write func([]byte) error, stats *FECStats) *fecSender {
	s := &fecSender{write: write, stats: stats}
	s.timer = time.AfterFunc(time.Hour, s.flush)
	s.timer.Stop()
	return s
}

func (s *fecSender) send(p []byte) error {
	frame := make([]byte, fecSourceHeader+len(p))
	frame[0] = fecSourceFrame
	copy(frame[fecSourceHeader:], p)
	s.mu.Lock()
	binary.BigEndian.PutUint32(frame[1:], s.gen)
	frame[5] = byte(len(s.sources))
	s.sources = append(s.sources, frame[fecSourceHeader:])
	s.bytes += len(p)
	var repairs [][]byte
	if len(s.sources) >= fecMaxSources {
		repairs = s.closeLocked()
	} else if !s.closed {
		s.timer.Reset(fecQuiet)
	}
	s.mu.Unlock()
	s.stats.SourcesSent.Add(1)
	err := s.write(frame)
	s.sendRepairs(repairs)
	return err
}

func (s *fecSender) flush() {
	s.mu.Lock()
	repairs := s.closeLocked()
	s.mu.Unlock()
	s.sendRepairs(repairs)
}

func (s *fecSender) sendRepairs(repairs [][]byte) {
	for _, r := range repairs {
		if s.write(r) == nil {
			s.stats.RepairsSent.Add(1)
		}
	}
}

// closeLocked ends the open generation and returns its repairs.
func (s *fecSender) closeLocked() [][]byte {
	k := len(s.sources)
	if k == 0 {
		return nil
	}
	target := fecTarget
	if s.bytes <= fecSmall {
		target = fecTargetSmall
	}
	n := fec.RepairsFor(k, fecLoss, target)
	repairs := make([][]byte, 0, n)
	for seed := 0; seed < n; seed++ {
		coded := fec.Encode(s.sources, fec.Coefficients(s.gen, uint16(seed), k))
		frame := make([]byte, fecRepairHeader+len(coded))
		frame[0] = fecRepairFrame
		binary.BigEndian.PutUint32(frame[1:], s.gen)
		frame[5] = byte(k)
		binary.BigEndian.PutUint16(frame[6:], uint16(seed))
		copy(frame[fecRepairHeader:], coded)
		repairs = append(repairs, frame)
	}
	s.stats.Generations.Add(1)
	s.gen++
	s.sources = nil
	s.bytes = 0
	return repairs
}

func (s *fecSender) close() {
	s.mu.Lock()
	s.closed = true
	s.timer.Stop()
	s.mu.Unlock()
}

// fecReceiver decodes one peer's generations. Not safe for concurrent use.
type fecReceiver struct {
	stats *FECStats
	gens  map[uint32]*fec.Decoder
	order []uint32
}

func newFECReceiver(stats *FECStats) *fecReceiver {
	return &fecReceiver{stats: stats, gens: make(map[uint32]*fec.Decoder)}
}

func (r *fecReceiver) decoder(gen uint32) *fec.Decoder {
	d, ok := r.gens[gen]
	if ok {
		return d
	}
	if len(r.order) > 0 && gen+fecKeepGenerations < r.order[len(r.order)-1] {
		return nil // too old
	}
	d = fec.NewDecoder()
	r.gens[gen] = d
	r.order = append(r.order, gen)
	if len(r.order) > fecKeepGenerations {
		delete(r.gens, r.order[0])
		r.order = r.order[1:]
	}
	return d
}

// receive takes one decrypted frame and returns the QUIC packet it carries
// (nil for a repair or a bad frame) and the packets it let the receiver
// rebuild. Returned slices are copies.
func (r *fecReceiver) receive(frame []byte) (packet []byte, rebuilt [][]byte) {
	switch {
	case len(frame) > fecSourceHeader && frame[0] == fecSourceFrame:
		r.stats.SourcesReceived.Add(1)
		packet = append([]byte(nil), frame[fecSourceHeader:]...)
		if d := r.decoder(binary.BigEndian.Uint32(frame[1:])); d != nil && !d.Done() {
			got, _ := d.AddSource(int(frame[5]), packet)
			rebuilt = r.collect(got)
		}
		return packet, rebuilt
	case len(frame) > fecRepairHeader+2 && frame[0] == fecRepairFrame:
		r.stats.RepairsReceived.Add(1)
		gen := binary.BigEndian.Uint32(frame[1:])
		k := int(frame[5])
		d := r.decoder(gen)
		if d == nil || d.Done() || k == 0 {
			return nil, nil
		}
		coded := append([]byte(nil), frame[fecRepairHeader:]...)
		got, _ := d.AddRepair(k, fec.Coefficients(gen, binary.BigEndian.Uint16(frame[6:]), k), coded)
		return nil, r.collect(got)
	}
	return nil, nil
}

func (r *fecReceiver) collect(got map[int][]byte) [][]byte {
	if len(got) == 0 {
		return nil
	}
	out := make([][]byte, 0, len(got))
	for _, p := range got {
		out = append(out, p)
	}
	r.stats.Rebuilt.Add(uint64(len(out)))
	return out
}

// fecClientConn is the client's connected socket as QUIC sees it.
type fecClientConn struct {
	net.Conn
	codec  *meowCodec
	stats  FECStats
	sender *fecSender
	recv   *fecReceiver
	queue  [][]byte
	buf    []byte
}

func newFECClientConn(conn net.Conn, password string) *fecClientConn {
	raisePathBuffers(conn)
	c := &fecClientConn{Conn: conn, codec: newMeowCodec(password, false), buf: make([]byte, meowMaxDatagram+64)}
	c.sender = newFECSender(func(frame []byte) error {
		return c.codec.Encode(frame, func(d []byte) error {
			_, err := conn.Write(d)
			return err
		})
	}, &c.stats)
	c.recv = newFECReceiver(&c.stats)
	return c
}

func (c *fecClientConn) Read(b []byte) (int, error) {
	for {
		if len(c.queue) > 0 {
			p := c.queue[0]
			c.queue = c.queue[1:]
			return copy(b, p), nil
		}
		n, err := c.Conn.Read(c.buf)
		if err != nil {
			return 0, err
		}
		plain, ok := c.codec.Decode(c.buf[:n], nil)
		if !ok {
			continue
		}
		packet, rebuilt := c.recv.receive(plain)
		c.queue = append(c.queue, rebuilt...)
		if packet != nil {
			return copy(b, packet), nil
		}
	}
}

func (c *fecClientConn) Write(b []byte) (int, error) {
	if len(b) > fecMaxPacket {
		return 0, errFECPacketSize
	}
	if err := c.sender.send(b); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (c *fecClientConn) Close() error {
	c.sender.close()
	return c.Conn.Close()
}

// fecServerConn is the listener's socket as QUIC sees it: one sender and
// receiver per peer address.
type fecServerConn struct {
	net.PacketConn
	codec *meowCodec

	mu    sync.Mutex
	peers map[string]*fecPeer
	swept time.Time

	queue []fecPending // read side only
	buf   []byte
}

type fecPeer struct {
	sender *fecSender
	recv   *fecReceiver
	stats  FECStats
	last   atomic.Int64 // unix nanoseconds
}

type fecPending struct {
	data []byte
	addr net.Addr
}

func newFECServerConn(conn net.PacketConn, password string) *fecServerConn {
	raisePathBuffers(conn)
	return &fecServerConn{PacketConn: conn, codec: newMeowCodec(password, true), peers: make(map[string]*fecPeer), buf: make([]byte, meowMaxDatagram+64)}
}

func (c *fecServerConn) peer(addr net.Addr) *fecPeer {
	key := addr.String()
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.swept) > fecPeerIdle/4 {
		c.swept = now
		for k, p := range c.peers {
			if now.UnixNano()-p.last.Load() > int64(fecPeerIdle) {
				p.sender.close()
				delete(c.peers, k)
			}
		}
	}
	p, ok := c.peers[key]
	if !ok {
		p = &fecPeer{}
		p.sender = newFECSender(func(frame []byte) error {
			return c.codec.Encode(frame, func(d []byte) error {
				_, err := c.PacketConn.WriteTo(d, addr)
				return err
			})
		}, &p.stats)
		p.recv = newFECReceiver(&p.stats)
		c.peers[key] = p
	}
	p.last.Store(now.UnixNano())
	return p
}

// PeerStats returns the counters of one peer, if it has state.
func (c *fecServerConn) PeerStats(addr net.Addr) (*FECStats, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.peers[addr.String()]
	if !ok {
		return nil, false
	}
	return &p.stats, true
}

func (c *fecServerConn) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		if len(c.queue) > 0 {
			p := c.queue[0]
			c.queue = c.queue[1:]
			return copy(b, p.data), p.addr, nil
		}
		n, addr, err := c.PacketConn.ReadFrom(c.buf)
		if err != nil {
			return 0, nil, err
		}
		plain, ok := c.codec.Decode(c.buf[:n], addr)
		if !ok {
			continue
		}
		packet, rebuilt := c.peer(addr).recv.receive(plain)
		for _, r := range rebuilt {
			c.queue = append(c.queue, fecPending{r, addr})
		}
		if packet != nil {
			return copy(b, packet), addr, nil
		}
	}
}

func (c *fecServerConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	if len(b) > fecMaxPacket {
		return 0, errFECPacketSize
	}
	if err := c.peer(addr).sender.send(b); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (c *fecServerConn) Close() error {
	c.mu.Lock()
	for _, p := range c.peers {
		p.sender.close()
	}
	c.mu.Unlock()
	return c.PacketConn.Close()
}
