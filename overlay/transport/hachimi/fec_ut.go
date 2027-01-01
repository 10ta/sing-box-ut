package hachimi

// Meow FEC (experimental, "fec": true in obfs on both ends): a layer between
// QUIC and the socket that sends repairs along with QUIC's packets, from which
// the far end rebuilds lost ones without a round trip (package fec). It does
// the Meow encryption itself, so QUIC runs without a PacketCodec on top of it.
//
// Frames, inside the Meow AEAD:
//
//	type u8 | sequence u16 | [report u32 [clump u8]] | body
//	source        (0x01): generation u32 | index u8 | QUIC packet
//	repair        (0x02): generation u32 | k u8 | seed u16 | coded symbol
//	plain         (0x03): QUIC packet, not protected
//	tally         (0x04): the receiver's counters (fecTally), for the peer's
//	                      trace | abilities u32, a bit each; 1: reads windows,
//	                      2: reads arrivals
//	window source (0x05): number u32 | QUIC packet
//	window repair (0x06): number u32 of the newest source covered | how many
//	                      are covered u8 | seed u16 | coded symbol
//	arrival       (0x07): when a frame came, see fec_delay_ut.go
//
// Type bit 0x80 says a report follows the sequence: the loss the sender of
// the frame measures on what it receives (share u16 of 65535, frames it is
// worth u16). Bit 0x40, only on window sources: the report ends with how
// unevenly the losses come (clump, in sixteenths).
//
// Repairs are sized by measured loss, as in streaming FEC that adapts to
// the path (Tetrys, RFC 9407; Tambur, NSDI '23):
//   - Each end numbers every frame it sends; the receiver counts the
//     numbers that never arrived (lossWindow) and reports their share every
//     fecReportEvery frames, on the next frame it sends.
//   - A sender sizes repairs by the peer's latest report. Before one, the
//     loss this end measures on what it receives stands in, once it rests
//     on lossGuessFrames; a client also starts a new connection from the
//     last connection's figures (fecMemory). With none of these fecUnknown
//     does: the first flights are the handshake, which somebody waits for,
//     and the server's takes several packets for its certificates.
//   - The share gets a margin (lossToRepair), as it is measured. Repairs then
//     make up for the losses with probability fecSure: where they do not, QUIC
//     waits a round trip to send again.
//   - With path selection every path is a FEC stream of its own, with its
//     own numbers, sources and loss: the client has a fecClientConn per
//     socket, the server a fecPeer per source address.
//
// Which packets a repair covers and when it is sent, see fec_window_ut.go. An
// end uses windows as soon as it knows that the peer reads them: from the
// tally, which answers the first frame that arrives, or from the peer's own
// window frames. Until then, and with a peer from before windows, it groups
// packets into generations:
//   - A generation closes at fecMaxSources sources or after fecQuiet
//     without a packet to protect, and all its repairs follow. One of at most
//     fecSmallGroup bytes, a request, is made fecCertain.
//   - Packets shorter than fecSmall are sent plain. Below QUIC the frames are
//     encrypted, so size is the only sign of an acknowledgment-only packet.
//
// Repairs count towards max_mbps: they go at once, and data then waits until
// they are paid for (congestion.RateLimiter.Repair).
//
// Repairs also hide from QUIC what a full path drops. Where they crowd it, the
// sender finds a cap by itself (congestion.SelfCap, fec_cap_ut.go), from the
// tallies, which come every fecTallySoon during a download. Repairs count
// towards that cap too.
//
// Known gaps (see protocol/NOTES.md): QUIC still declares a rebuilt packet lost
// when three later ones are acknowledged first; path probes on candidate paths
// get repairs like data; no port hopping or adaptive MTU with fec; generation
// numbers do not wrap.

import (
	"container/list"
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"net"
	"strconv"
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
	fecPlainFrame   = 0x03
	fecTallyFrame   = 0x04
	fecWindowSource = 0x05
	fecWindowRepair = 0x06
	fecReportFlag   = 0x80
	fecClumpFlag    = 0x40

	fecPrefix     = 1 + 2 // type, sequence
	fecReportSize = 4
	fecClumpSize  = 1
	fecSourceBody = 4 + 1     // generation, index
	fecRepairBody = 4 + 1 + 2 // generation, k, seed
	// The largest QUIC packet: as a source with a report, of either kind, and
	// as a repair symbol (2-byte length prefix), it fits Meow's inner limit.
	fecMaxPacket = meowMaxPacket - (fecPrefix + fecReportSize + fecSourceBody)

	fecSmall      = 128 // bytes; less may be an acknowledgment
	fecSure       = 0.995
	fecMaxLoss    = 0.8
	fecMaxSources = 64
	fecQuiet      = 2 * time.Millisecond
	fecSmallGroup = 512
	fecCertain    = 0.999

	fecReportEvery = 16
	// How often, at most, a receiver tells its peer its counters.
	fecTallyEvery = 2 * time.Second
	fecTallySoon  = 200 * time.Millisecond // during a download, see SelfCap
	// Frames a later one may overtake before an earlier one counts as lost.
	fecReorder = 32
	// Generations a receiver keeps per peer: a source or repair of an older
	// one is still delivered or dropped, but not decoded.
	fecKeepGenerations = 16
	fecPeerIdle        = 2 * time.Minute
	// Addresses the server has state for though nothing went back to them. A
	// client gets its answer in milliseconds; one datagram seen on the path can
	// be sent again from any number of addresses.
	fecMaxStrangers = 1024
)

// fecUnknown stands in for the loss of a path nobody has measured yet. It
// serves for the first few dozen packets only.
var fecUnknown = packLoss(0.2, lossGuessFrames)

// fecBeforeWindows and fecBeforeArrivals make new ends like those from before
// windows and before arrivals, for tests.
var fecBeforeWindows, fecBeforeArrivals atomic.Bool

var errFECPacketSize = errors.New("meow fec: QUIC packet too large")

// fecKind is a frame's type without the flags.
func fecKind(tag byte) byte { return tag &^ (fecReportFlag | fecClumpFlag) }

func fecIsRepair(tag byte) bool {
	return fecKind(tag) == fecRepairFrame || fecKind(tag) == fecWindowRepair
}

func configureMeowFEC(config *quic.Config, cc *congestion.Options) {
	cc.DatagramOverhead = meowOverhead + fecPrefix + fecSourceBody
	config.InitialPacketSize = fecMaxPacket
	config.DisablePathMTUDiscovery = true
}

// ---- loss measurement (see fec_loss_ut.go) ----

// fecArrivals counts the sequence numbers of one peer's frames that never
// arrived. A number counts once fecReorder later ones have been seen.
type fecArrivals struct {
	started bool
	high    uint64 // the highest number seen, extended past 16 bits
	next    uint64 // the lowest number not yet counted
	arrived [4]uint64
	window  lossWindow
	since   int // counted since the last report
	run     int // numbers lost in a row up to next
	tally   fecTally
}

// fecTally says what became of one direction's frames, as its receiver saw
// it, all counted since the path began: how losses come (runs) and why those
// that FEC did not repair were not. For diagnosis only.
type fecTally struct {
	arrived, lost, late uint32
	// Runs of numbers lost in a row, by length: 1, 2-3, 4-7, 8-15, 16-31, 32+.
	runs    [6]uint32
	rebuilt uint32
	// Sources missing for good, by why: in generations no repair of which
	// arrived (none was sent, or all were lost), and in short generations,
	// which had repairs but too few.
	bare, shortGenerations, shortMissing uint32
}

func (t *fecTally) fields() []*uint32 {
	f := []*uint32{&t.arrived, &t.lost, &t.late}
	for i := range t.runs {
		f = append(f, &t.runs[i])
	}
	return append(f, &t.rebuilt, &t.bare, &t.shortGenerations, &t.shortMissing)
}

// fecTallySize is what append writes.
const fecTallySize = 4 * 13

func (t *fecTally) append(b []byte) []byte {
	for _, v := range t.fields() {
		b = binary.BigEndian.AppendUint32(b, *v)
	}
	return b
}

// parse reads what append wrote; a later version may add fields.
func (t *fecTally) parse(b []byte) bool {
	f := t.fields()
	if len(b) < 4*len(f) {
		return false
	}
	for i, v := range f {
		*v = binary.BigEndian.Uint32(b[4*i:])
	}
	return true
}

func (t *fecTally) String() string {
	return fmt.Sprintf("arrived %d lost %d late %d runs %d/%d/%d/%d/%d/%d rebuilt %d missing bare %d short %d in %d",
		t.arrived, t.lost, t.late, t.runs[0], t.runs[1], t.runs[2], t.runs[3], t.runs[4], t.runs[5],
		t.rebuilt, t.bare, t.shortMissing, t.shortGenerations)
}

func (a *fecArrivals) bit(n uint64) (word *uint64, mask uint64) {
	return &a.arrived[n/64%4], 1 << (n % 64)
}

// arrive records one number and returns whether a report is due.
func (a *fecArrivals) arrive(seq uint16) bool {
	if !a.started {
		a.started = true
		a.high = 1<<16 | uint64(seq)
		a.next = a.high
	}
	n := a.high&^0xffff | uint64(seq)
	switch {
	case n+1<<15 < a.high:
		n += 1 << 16
	case n > a.high+1<<15:
		n -= 1 << 16
	}
	if n > a.high+4096 { // not the same sequence: start again
		*a = fecArrivals{window: a.window, since: a.since, tally: a.tally}
		return a.arrive(seq)
	}
	if n < a.next {
		a.tally.late++
		return false // late, already counted as lost
	}
	if n > a.high {
		a.high = n
	}
	due := false
	for a.next+fecReorder <= a.high {
		word, mask := a.bit(a.next)
		lost := *word&mask == 0
		a.window.record(lost)
		a.count(lost)
		*word &^= mask
		a.next++
		a.since++
		if a.since >= fecReportEvery {
			a.since = 0
			due = true
		}
	}
	word, mask := a.bit(n)
	*word |= mask
	return due
}

func (a *fecArrivals) count(lost bool) {
	if lost {
		a.tally.lost++
		a.run++
		return
	}
	a.tally.arrived++
	if a.run > 0 {
		a.tally.runs[min(bits.Len(uint(a.run)), len(a.tally.runs))-1]++
		a.run = 0
	}
}

// fecMemory carries a client's figures from one connection to the next on
// the same server: what it measured on the downlink and what the server
// reported of the uplink.
type fecMemory struct{ down, up atomic.Uint32 }

// FECStats counts one end's frames and holds its loss figures.
type FECStats struct {
	trace bool // immutable for the lifetime of this path
	old   bool // likewise: neither uses windows nor says it reads them
	mute  bool // likewise: neither sends arrivals nor says it reads them

	SourcesSent, RepairsSent, PlainSent, SourcesReceived, RepairsReceived, Rebuilt, Generations atomic.Uint64

	tx, rx      fecBytes
	writeErrors atomic.Uint64

	measured  atomic.Uint32 // packed loss of what this end receives
	told      atomic.Uint32 // packed loss of what it sends, as the peer reported
	reportDue atomic.Bool

	measuredClump atomic.Uint32 // of the loss measured, as packClump
	toldClump     atomic.Uint32
	windows       atomic.Bool // the peer reads windows
	arrivals      atomic.Bool // the peer reads arrivals
	delays        fecDelays   // of what this end sends
	selfCap       congestion.SelfCap

	received atomic.Pointer[fecTally] // of what this end receives
	peer     atomic.Pointer[fecTally] // of what it sends, as the peer said
}

func (s *FECStats) String() string {
	u := func(v uint64) string { return strconv.FormatUint(v, 10) }
	l := func(v uint32) string {
		share, seen := unpackLoss(v)
		return strconv.FormatFloat(share*100, 'f', 1, 64) + "% of " + strconv.Itoa(seen)
	}
	line := "fec sent " + u(s.SourcesSent.Load()) + " sources " + u(s.RepairsSent.Load()) + " repairs " + u(s.PlainSent.Load()) + " plain in " +
		u(s.Generations.Load()) + " generations, received " + u(s.SourcesReceived.Load()) + " sources " + u(s.RepairsReceived.Load()) +
		" repairs, rebuilt " + u(s.Rebuilt.Load()) + ", loss received " + l(s.measured.Load()) + " sent " + l(s.told.Load())
	if t := s.peer.Load(); t != nil {
		line += "; peer " + t.String()
	}
	if t := s.received.Load(); t != nil {
		line += "; here " + t.String()
	}
	return line
}

// ---- sender ----

// fecSender numbers one peer's frames and sends the repairs of its packets.
type fecSender struct {
	write func(frame []byte) error // encrypts and sends one frame
	stats *FECStats

	mu      sync.Mutex
	seq     uint16
	gen     uint32
	sources [][]byte // of the open generation
	bytes   int
	window  *fecWindow // nil: generations
	timer   *time.Timer
	soon    bool // the timer waits for the end of data
	closed  bool
	number  uint64    // of the next frame, which seq is the end of
	marks   *fecMarks // nil before the first
	pace    fecPace
	judged  fecTally // the peer's counters that the cap has seen; read side
}

func newFECSender(write func([]byte) error, stats *FECStats) *fecSender {
	s := &fecSender{write: write, stats: stats}
	s.timer = time.AfterFunc(time.Hour, s.flush)
	s.timer.Stop()
	return s
}

func (s *fecSender) send(p []byte) error {
	s.mu.Lock()
	var repairs [][]byte
	if s.window == nil && !s.stats.old && s.stats.windows.Load() {
		repairs = s.closeLocked()
		s.window = new(fecWindow)
	}
	var frame []byte
	if s.window == nil {
		frame, repairs = s.groupLocked(p)
	} else {
		now := time.Now()
		s.pace.sent(now)
		frame = append(binary.BigEndian.AppendUint32(s.headLocked(fecWindowSource, fecWindowBody+len(p)), s.window.put(p, now)), p...)
		if len(p) >= fecSmall && s.stats.arrivals.Load() {
			s.stats.delays.leave(binary.BigEndian.Uint16(frame[1:]), now)
		}
		repairs = append(repairs, s.dueLocked(now, false)...)
		s.waitLocked(len(p) < fecSmall)
		s.stats.SourcesSent.Add(1)
	}
	s.mu.Unlock()
	err := s.write(frame)
	s.sendRepairs(repairs)
	return err
}

// headLocked starts the next frame, with room for a body. A report that is
// due goes with a packet: a repair has no room for it.
func (s *fecSender) headLocked(kind byte, body int) []byte {
	frame := make([]byte, fecPrefix, fecPrefix+fecReportSize+fecClumpSize+body)
	binary.BigEndian.PutUint16(frame[1:], s.seq)
	s.seq++
	s.markLocked(body)
	if kind != fecTallyFrame && kind != fecArrivalFrame && !fecIsRepair(kind) && s.stats.reportDue.Swap(false) {
		frame = binary.BigEndian.AppendUint32(frame, s.stats.measured.Load())
		if kind == fecWindowSource {
			kind |= fecClumpFlag
			frame = append(frame, byte(s.stats.measuredClump.Load()))
		}
		kind |= fecReportFlag
	}
	frame[0] = kind
	return frame
}

// groupLocked makes a packet a source of the open generation, or plain.
func (s *fecSender) groupLocked(p []byte) (frame []byte, repairs [][]byte) {
	if len(p) < fecSmall {
		s.stats.PlainSent.Add(1)
		return append(s.headLocked(fecPlainFrame, len(p)), p...), nil
	}
	s.stats.SourcesSent.Add(1)
	frame = binary.BigEndian.AppendUint32(s.headLocked(fecSourceFrame, fecSourceBody+len(p)), s.gen)
	frame = append(append(frame, byte(len(s.sources))), p...)
	s.sources = append(s.sources, frame[len(frame)-len(p):])
	s.bytes += len(p)
	if len(s.sources) >= fecMaxSources {
		return frame, s.closeLocked()
	}
	s.waitLocked(false)
	return frame, nil
}

// waitLocked sets the timer that says nothing follows. A small packet does not
// put off the end of the data before it.
func (s *fecSender) waitLocked(small bool) {
	if s.closed || small && s.soon {
		return
	}
	s.soon = !small
	switch {
	case s.window == nil:
		s.timer.Reset(fecQuiet)
	case small:
		s.timer.Reset(fecSmallTime)
	default:
		s.timer.Reset(s.pace.quiet())
	}
}

// dueLocked makes the repairs that windows want now.
func (s *fecSender) dueLocked(now time.Time, end bool) (repairs [][]byte) {
	n, count := s.window.missing(now, s.loss(), unpackClump(byte(s.stats.toldClump.Load())), s.stats.selfCap.On(), end)
	for range n {
		repairs = append(repairs, s.window.append(s.headLocked(fecWindowRepair, fecRepairBody+fec.SymbolSize(fecMaxPacket)), count))
	}
	return repairs
}

// sendTally tells the peer this end's counters and what it can read.
func (s *fecSender) sendTally(t *fecTally) {
	s.mu.Lock()
	frame := t.append(s.headLocked(fecTallyFrame, fecTallySize+fecAbilitiesSize))
	s.mu.Unlock()
	if !s.stats.old {
		can := uint32(fecReadsWindows)
		if !s.stats.mute {
			can |= fecReadsArrivals
		}
		frame = binary.BigEndian.AppendUint32(frame, can)
	}
	_ = s.write(frame)
}

// flush runs when nothing followed for a while.
func (s *fecSender) flush() {
	s.mu.Lock()
	repairs := s.closeLocked()
	s.soon = false
	if s.window != nil && !s.closed {
		repairs = append(repairs, s.dueLocked(time.Now(), true)...)
	}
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

// loss is the packed share repairs are sized by: the peer's report, or
// before one, what this end measures on the other direction, or a guess.
func (s *fecSender) loss() uint32 {
	if v := s.stats.told.Load(); v != 0 {
		if loss, ok := s.stats.selfCap.Loss(); ok {
			if rate, _ := unpackLoss(v); loss < rate {
				return packLoss(loss, congestion.SelfCapFrames)
			}
		}
		return v
	}
	if v := s.stats.measured.Load(); v&0xffff >= lossGuessFrames {
		return v
	}
	return fecUnknown
}

// closeLocked starts a new generation and makes the repairs of the last one.
func (s *fecSender) closeLocked() [][]byte {
	k := len(s.sources)
	if k == 0 {
		return nil
	}
	target := fecSure
	if s.bytes <= fecSmallGroup {
		target = fecCertain
	}
	n := fec.RepairsFor(k, lossToRepair(s.loss()), target)
	repairs := make([][]byte, 0, n)
	for seed := 0; seed < n; seed++ {
		coded := fec.Encode(s.sources, fec.Coefficients(s.gen, uint16(seed), k))
		frame := make([]byte, fecPrefix+fecRepairBody+len(coded))
		frame[0] = fecRepairFrame
		binary.BigEndian.PutUint16(frame[1:], s.seq)
		s.seq++
		s.markLocked(len(frame) - fecPrefix)
		binary.BigEndian.PutUint32(frame[fecPrefix:], s.gen)
		frame[fecPrefix+4] = byte(k)
		binary.BigEndian.PutUint16(frame[fecPrefix+5:], uint16(seed))
		copy(frame[fecPrefix+fecRepairBody:], coded)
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

// ---- receiver ----

// fecReceiver decodes one peer's repairs and measures its loss. Not safe for
// concurrent use.
type fecReceiver struct {
	stats    *FECStats
	memory   *fecMemory // nil on the server
	arrivals fecArrivals
	tallied  time.Time // when the last tally was due
	counted  uint32    // frames in it
	shown    time.Time // see show
	latest   fecLatest
	arrival  func(body []byte, now time.Time) // takes the peer's arrival frames
	judge    func(t *fecTally, now time.Time) // and its counters
	fresh    bool                             // anything but a tally arrived since
	gens     map[uint32]*fec.Decoder
	order    []uint32
	window   *fec.Rebuilder // nil until the peer uses windows
}

func newFECReceiver(stats *FECStats, memory *fecMemory) *fecReceiver {
	r := &fecReceiver{stats: stats, memory: memory, gens: make(map[uint32]*fec.Decoder)}
	if memory != nil {
		if v := memory.down.Load(); v != 0 {
			share, _ := unpackLoss(v)
			r.arrivals.window.guess(share)
			stats.measured.Store(packLoss(share, lossGuessFrames))
			stats.reportDue.Store(true)
		}
		if v := memory.up.Load(); v != 0 {
			share, _ := unpackLoss(v)
			stats.told.Store(packLoss(share, lossGuessFrames))
		}
	}
	return r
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
		r.retire(r.gens[r.order[0]])
		delete(r.gens, r.order[0])
		r.order = r.order[1:]
	}
	return d
}

// retire counts what a generation still lacks when it is given up.
func (r *fecReceiver) retire(d *fec.Decoder) {
	n, closed := d.Missing()
	if n <= 0 {
		return
	}
	t := &r.arrivals.tally
	if !closed {
		t.bare += uint32(n)
		return
	}
	t.shortGenerations++
	t.shortMissing += uint32(n)
}

// dueTally returns the counters when it is time to tell the peer. A tally
// does not call for one back: idle ends would keep answering each other.
func (r *fecReceiver) dueTally(now time.Time) *fecTally {
	r.show(now)
	counted := r.arrivals.tally.arrived + r.arrivals.tally.lost
	soon := counted-r.counted >= congestion.SelfCapFrames && now.Sub(r.tallied) >= fecTallySoon
	if !r.fresh || !soon && now.Sub(r.tallied) < fecTallyEvery {
		return nil
	}
	r.tallied, r.fresh, r.counted = now, false, counted
	t := r.tally()
	r.stats.received.Store(&t)
	return &t
}

// tally returns the counters so far.
func (r *fecReceiver) tally() fecTally {
	t := r.arrivals.tally
	t.rebuilt = uint32(r.stats.Rebuilt.Load())
	if w := r.window; w != nil {
		t.bare += w.Bare
		t.shortMissing += w.Short
		t.shortGenerations += w.Runs
	}
	return t
}

// receive takes one decrypted frame and returns the QUIC packet it carries
// (nil for a repair or a bad frame) and the packets it let the receiver
// rebuild. The packet is part of the frame; those rebuilt are copies.
func (r *fecReceiver) receive(frame []byte) (packet []byte, rebuilt [][]byte) {
	if len(frame) <= fecPrefix {
		return nil, nil
	}
	kind := fecKind(frame[0])
	if kind < fecSourceFrame || kind > fecArrivalFrame {
		return nil, nil
	}
	if r.stats.trace {
		r.stats.rx.add(frame[0], len(frame)+meowOverhead)
	}
	r.fresh = r.fresh || kind != fecTallyFrame && kind != fecArrivalFrame
	body := frame[fecPrefix:]
	if frame[0]&fecReportFlag != 0 {
		if len(body) < fecReportSize {
			return nil, nil
		}
		if v := binary.BigEndian.Uint32(body); v != 0 {
			r.stats.told.Store(v)
			if r.memory != nil {
				r.memory.up.Store(v)
			}
		}
		body = body[fecReportSize:]
		if frame[0]&fecClumpFlag != 0 {
			if len(body) < fecClumpSize {
				return nil, nil
			}
			r.stats.toldClump.Store(uint32(body[0]))
			body = body[fecClumpSize:]
		}
	}
	if r.arrivals.arrive(binary.BigEndian.Uint16(frame[1:])) {
		v := packLoss(r.arrivals.window.rate, r.arrivals.window.weight)
		r.stats.measured.Store(v)
		r.stats.measuredClump.Store(uint32(packClump(r.arrivals.window.spread)))
		r.stats.reportDue.Store(true)
		if r.memory != nil {
			r.memory.down.Store(v)
		}
	}
	switch kind {
	case fecTallyFrame:
		if t := new(fecTally); t.parse(body) {
			r.stats.peer.Store(t)
			if r.judge != nil {
				r.judge(t, time.Now())
			}
			if abilities := body[fecTallySize:]; len(abilities) >= fecAbilitiesSize {
				can := binary.BigEndian.Uint32(abilities)
				if can&fecReadsWindows != 0 {
					r.stats.windows.Store(true)
				}
				if can&fecReadsArrivals != 0 && !r.stats.old && !r.stats.mute {
					r.stats.arrivals.Store(true)
				}
			}
		}
		return nil, nil
	case fecArrivalFrame:
		if r.arrival != nil {
			r.arrival(body, time.Now())
		}
		return nil, nil
	case fecPlainFrame:
		if len(body) == 0 {
			return nil, nil
		}
		return body, nil
	case fecSourceFrame:
		if len(body) <= fecSourceBody {
			return nil, nil
		}
		r.stats.SourcesReceived.Add(1)
		packet = append([]byte(nil), body[fecSourceBody:]...)
		if d := r.decoder(binary.BigEndian.Uint32(body)); d != nil && !d.Done() {
			got, _ := d.AddSource(int(body[4]), packet)
			rebuilt = r.collect(got)
		}
		return packet, rebuilt
	case fecWindowSource:
		if len(body) <= fecWindowBody {
			return nil, nil
		}
		r.stats.SourcesReceived.Add(1)
		packet = body[fecWindowBody:]
		r.latest.note(binary.BigEndian.Uint16(frame[1:]), len(packet))
		rebuilt = r.rebuilder().Source(binary.BigEndian.Uint32(body), packet)
		r.stats.Rebuilt.Add(uint64(len(rebuilt)))
		return packet, rebuilt
	case fecWindowRepair:
		if len(body) <= fecRepairBody+2 {
			return nil, nil
		}
		r.stats.RepairsReceived.Add(1)
		rebuilt = r.rebuilder().Repair(binary.BigEndian.Uint32(body), int(body[4]), binary.BigEndian.Uint16(body[5:]), body[fecRepairBody:])
		r.stats.Rebuilt.Add(uint64(len(rebuilt)))
		return nil, rebuilt
	default:
		if len(body) <= fecRepairBody+2 {
			return nil, nil
		}
		r.stats.RepairsReceived.Add(1)
		gen := binary.BigEndian.Uint32(body)
		k := int(body[4])
		d := r.decoder(gen)
		if d == nil || d.Done() || k == 0 {
			return nil, nil
		}
		coded := append([]byte(nil), body[fecRepairBody:]...)
		got, _ := d.AddRepair(k, fec.Coefficients(gen, binary.BigEndian.Uint16(body[5:]), k), coded)
		return nil, r.collect(got)
	}
}

// rebuilder returns the state for the peer's windows. Who sends them reads
// them too.
func (r *fecReceiver) rebuilder() *fec.Rebuilder {
	if r.window == nil {
		r.window = new(fec.Rebuilder)
		r.stats.windows.Store(true)
	}
	return r.window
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

// ---- sockets ----

// fecClientConn is the client's connected socket as QUIC sees it.
type fecClientConn struct {
	net.Conn
	codec  *meowCodec
	stats  FECStats
	sender *fecSender
	recv   *fecReceiver
	queue  [][]byte
	buf    []byte

	limiter *congestion.RateLimiter // repairs are charged to it; nil: no cap
}

func newFECClientConn(conn net.Conn, password string, memory *fecMemory, trace bool) *fecClientConn {
	raisePathBuffers(conn)
	header := ipUDPHeader(conn.RemoteAddr())
	c := &fecClientConn{Conn: conn, codec: newMeowCodec(password, false), buf: make([]byte, meowMaxDatagram+64)}
	c.stats.trace, c.stats.old, c.stats.mute = trace, fecBeforeWindows.Load(), fecBeforeArrivals.Load()
	c.sender = newFECSender(func(frame []byte) error {
		return c.codec.Encode(frame, func(d []byte) error {
			n, err := conn.Write(d)
			if c.stats.trace {
				c.stats.wrote(frame[0], len(d), n, err)
			}
			if fecIsRepair(frame[0]) && err == nil {
				c.limiter.Repair(uint64(len(d)) + header)
				c.stats.selfCap.Repair(uint64(len(d)) + header)
			}
			return err
		})
	}, &c.stats)
	c.recv = newFECReceiver(&c.stats, memory)
	c.recv.arrival, c.recv.judge = c.sender.told, c.sender.judge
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
		c.sender.answer(c.recv)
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
	trace bool
	old   bool // see FECStats, as mute
	mute  bool

	limiter *congestion.RateLimiter // repairs are charged to it; nil: no cap

	mu        sync.Mutex
	peers     map[string]*fecPeer
	strangers list.List // the peers not yet answered, oldest first
	swept     time.Time

	queue []fecPending // read side only
	buf   []byte
}

type fecPeer struct {
	sender   *fecSender
	recv     *fecReceiver
	stats    FECStats
	last     atomic.Int64  // unix nanoseconds
	key      string        // in fecServerConn.peers
	stranger *list.Element // in fecServerConn.strangers; nil once answered
}

type fecPending struct {
	data []byte
	addr net.Addr
}

func newFECServerConn(conn net.PacketConn, password string, trace bool) *fecServerConn {
	raisePathBuffers(conn)
	return &fecServerConn{PacketConn: conn, trace: trace, old: fecBeforeWindows.Load(), mute: fecBeforeArrivals.Load(), codec: newMeowCodec(password, true), peers: make(map[string]*fecPeer), buf: make([]byte, meowMaxDatagram+64)}
}

// peer returns the state of an address; answer says that QUIC sends to it.
func (c *fecServerConn) peer(addr net.Addr, answer bool) *fecPeer {
	key := addr.String()
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.swept) > fecPeerIdle/4 {
		c.swept = now
		for _, p := range c.peers {
			if now.UnixNano()-p.last.Load() > int64(fecPeerIdle) {
				c.drop(p)
			}
		}
	}
	p, ok := c.peers[key]
	if !ok {
		p = &fecPeer{key: key}
		p.stats.trace, p.stats.old, p.stats.mute = c.trace, c.old, c.mute
		header := ipUDPHeader(addr)
		p.sender = newFECSender(func(frame []byte) error {
			return c.codec.Encode(frame, func(d []byte) error {
				n, err := c.PacketConn.WriteTo(d, addr)
				if p.stats.trace {
					p.stats.wrote(frame[0], len(d), n, err)
				}
				if fecIsRepair(frame[0]) && err == nil {
					c.limiter.Repair(uint64(len(d)) + header)
					p.stats.selfCap.Repair(uint64(len(d)) + header)
				}
				return err
			})
		}, &p.stats)
		p.recv = newFECReceiver(&p.stats, nil)
		p.recv.arrival, p.recv.judge = p.sender.told, p.sender.judge
		c.peers[key] = p
		if !answer {
			if c.strangers.Len() >= fecMaxStrangers {
				c.drop(c.strangers.Front().Value.(*fecPeer))
			}
			p.stranger = c.strangers.PushBack(p)
		}
	}
	if answer {
		c.known(p)
	}
	p.last.Store(now.UnixNano())
	return p
}

// known takes a peer off the strangers; mu is held.
func (c *fecServerConn) known(p *fecPeer) {
	if p.stranger != nil {
		c.strangers.Remove(p.stranger)
		p.stranger = nil
	}
}

// drop forgets a peer; mu is held. One that comes back starts anew and loses
// no more than its loss figures.
func (c *fecServerConn) drop(p *fecPeer) {
	c.known(p)
	p.sender.close()
	delete(c.peers, p.key)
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
		peer := c.peer(addr, false)
		packet, rebuilt := peer.recv.receive(plain)
		peer.sender.answer(peer.recv)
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
	if err := c.peer(addr, true).sender.send(b); err != nil {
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
