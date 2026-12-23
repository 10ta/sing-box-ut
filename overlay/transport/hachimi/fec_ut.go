package hachimi

// Meow FEC (experimental, "fec": true in obfs on both ends): a layer between
// QUIC and the socket that sends each QUIC packet as a source of a
// generation and, when the generation closes, repairs that let the far end
// rebuild lost packets without a round trip (package fec). It does the Meow
// encryption itself, so QUIC runs without a PacketCodec on top of it.
//
// Frames, inside the Meow AEAD:
//
//	type u8 | sequence u16 | [report u32] | body
//	source (0x01): generation u32 | index u8 | QUIC packet
//	repair (0x02): generation u32 | k u8 | seed u16 | coded symbol
//	plain  (0x03): QUIC packet, in no generation
//	tally  (0x04): the receiver's counters (fecTally), for the peer's trace |
//	               features u32 (fecAnswers)
//	short  (0x05): highest sequence seen u16 | generations it cannot complete:
//	               generation u32, sources u8, repairs u8 (fec_deficit_ut.go)
//
// Type bit 0x80 says a report follows the sequence: the loss the sender of
// the frame measures on what it receives (share u16 of 65535, packets u16).
//
// Repairs are sized by measured loss, as in streaming FEC that adapts to
// the path (Tetrys, RFC 9407; Tambur, NSDI '23; the stripes of tsubasa):
//   - Each end numbers every frame it sends; the receiver counts the
//     numbers that never arrived (lossEstimate) and reports its share every
//     fecReportEvery frames, on the next frame it sends.
//   - A sender sizes repairs by the peer's latest report. Before one, the
//     loss this end measures on what it receives stands in, once it rests
//     on lossRecent frames; a client also starts a new connection from the
//     last connection's figures (fecMemory).
//   - A generation closes at fecMaxSources sources or after fecQuiet
//     without a packet to protect, and is sent the repairs that make it
//     whole with probability fecSure (fecCertain for at most fecSmall bytes:
//     a request). The share gets a margin of one standard error of its
//     measurement, as the loss of one generation strays from the average.
//     tsubasa supplies a full stripe only to an even chance, because it
//     repairs a shortfall itself and its rate control ignores random loss;
//     here a generation that falls short waits a round trip, and 1 MB is
//     some 13 generations, each of which can stall it. Bulk data gets less
//     ahead when the peer reports shortfalls (fec_deficit_ut.go).
//   - Packets shorter than fecMinProtected are sent plain. Below QUIC the
//     frames are encrypted, so size is the only sign of an acknowledgment-
//     only packet: acknowledgments repeat and are not worth repairs.
//   - With path selection every path is a FEC stream of its own, with its
//     own numbers, generations and loss: the client has a fecClientConn per
//     socket, the server a fecPeer per source address.
//
// The repairs of a large generation are coded on a goroutine of their own
// (runJobs), so that the connection goes on sending meanwhile.
//
// Repairs count towards max_mbps: they go at once, and data then waits until
// they are paid for (congestion.RateLimiter.Repair).
//
// Known gaps (see protocol/NOTES.md): repairs bypass the congestion
// controller, which without max_mbps sees them only as a smaller path; QUIC still declares a rebuilt packet lost when
// three later ones are acknowledged first; generations are at most 64
// packets, not a round trip of them; path probes on candidate paths get
// repairs like data; no port hopping or adaptive MTU with fec; generation
// numbers do not wrap.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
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
	fecSourceFrame = 0x01
	fecRepairFrame = 0x02
	fecPlainFrame  = 0x03
	fecTallyFrame  = 0x04
	fecShortFrame  = 0x05
	fecReportFlag  = 0x80

	fecPrefix     = 1 + 2 // type, sequence
	fecReportSize = 4
	fecSourceBody = 4 + 1     // generation, index
	fecRepairBody = 4 + 1 + 2 // generation, k, seed
	// The largest QUIC packet: as a source with a report, and as a repair
	// symbol (2-byte length prefix), it fits Meow's inner limit.
	fecMaxPacket = meowMaxPacket - (fecPrefix + fecReportSize + fecSourceBody)

	fecMinProtected = 128
	fecMaxSources   = 64
	fecQuiet        = 2 * time.Millisecond
	fecSure         = 0.995
	fecCertain      = 0.999
	fecSmall        = 512
	fecMaxLoss      = 0.8

	// A generation with more sources times repairs than fecInline is coded
	// aside: 64 with 35 take a 2 GHz arm64 core some 3 to 5 ms, which the
	// connection would spend sending nothing, longer than its pacer makes up
	// for. fecMaxUnsent bounds the repairs waiting for that.
	fecInline    = 256
	fecMaxUnsent = 256

	fecReportEvery = 16
	// How often, at most, a receiver tells its peer its counters.
	fecTallyEvery = 2 * time.Second
	// Frames a later one may overtake before an earlier one counts as lost.
	fecReorder = 32
	// Generations a receiver keeps per peer: a source or repair of an older
	// one is still delivered or dropped, but not decoded.
	fecKeepGenerations = 16
	fecPeerIdle        = 2 * time.Minute
)

var errFECPacketSize = errors.New("meow fec: QUIC packet too large")

func configureMeowFEC(config *quic.Config, cc *congestion.Options) {
	cc.DatagramOverhead = meowOverhead + fecPrefix + fecSourceBody
	config.InitialPacketSize = fecMaxPacket
	config.DisablePathMTUDiscovery = true
}

// ---- loss measurement ----

const (
	lossSpan   = 512 // frames the share is taken over
	lossRecent = 64  // the last frames, counted apart to notice a change
	lossHint   = 64  // frames a remembered share counts for
)

// lossEstimate is the share of frames lost lately: the mean over all of them
// until lossSpan, then a running mean over about lossSpan. The last
// lossRecent are also counted on their own; when their share is further from
// the long one than three standard errors of a lossRecent sample, the path
// has changed, and the estimate starts again from them once lossRecent more
// frames are of the new path.
type lossEstimate struct {
	share  float64
	seen   int
	recent uint64 // a bit per frame of the last lossRecent, set when lost
	filled int
	settle int
}

func (l *lossEstimate) add(lost bool) {
	x := 0.0
	if lost {
		x = 1
	}
	if l.seen < lossSpan {
		l.seen++
	}
	l.share += (x - l.share) / float64(l.seen)
	l.recent <<= 1
	if lost {
		l.recent |= 1
	}
	if l.filled < lossRecent {
		l.filled++
		return
	}
	recent := float64(bits.OnesCount64(l.recent)) / lossRecent
	if l.settle > 0 {
		l.settle--
		if l.settle == 0 {
			l.share, l.seen = recent, lossRecent
		}
		return
	}
	if l.seen <= lossRecent {
		return
	}
	// A share of none or all has no spread of its own; take the nearest
	// one a lossRecent sample can tell from it.
	p := min(max(l.share, 1.0/lossRecent), 1-1.0/lossRecent)
	if d := recent - l.share; d*d > 9*p*(1-p)/lossRecent {
		l.share, l.seen, l.settle = recent, lossRecent, lossRecent
	}
}

// A share and the frames it rests on, packed for a report: 0 says nothing.
func packLoss(share float64, seen int) uint32 {
	if seen <= 0 {
		return 0
	}
	return uint32(math.Round(min(max(share, 0), 1)*65535))<<16 | uint32(min(seen, 65535))
}

func unpackLoss(v uint32) (share float64, seen int) {
	return float64(v>>16) / 65535, int(v & 0xffff)
}

// sizedLoss is the share repairs are sized for: the reported one plus one
// standard error of a share measured over so many frames.
func sizedLoss(v uint32) float64 {
	p, n := unpackLoss(v)
	if n > 0 && p > 0 && p < 1 {
		p += math.Sqrt(p * (1 - p) / float64(n))
	}
	return min(p, fecMaxLoss)
}

// fecArrivals counts the sequence numbers of one peer's frames that never
// arrived. A number counts once fecReorder later ones have been seen.
type fecArrivals struct {
	started bool
	high    uint64 // the highest number seen, extended past 16 bits
	next    uint64 // the lowest number not yet counted
	arrived [4]uint64
	est     lossEstimate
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
		*a = fecArrivals{est: a.est, since: a.since, tally: a.tally}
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
		a.est.add(lost)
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

	SourcesSent, RepairsSent, PlainSent, SourcesReceived, RepairsReceived, Rebuilt, Generations, ToppedUp atomic.Uint64

	tx, rx      fecBytes
	writeErrors atomic.Uint64

	measured  atomic.Uint32 // packed loss of what this end receives
	told      atomic.Uint32 // packed loss of what it sends, as the peer reported
	answers   atomic.Bool   // the peer reports short generations, and tops up
	reportDue atomic.Bool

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
	if n := s.ToppedUp.Load(); n > 0 {
		line += "; topped up " + u(n)
	}
	return line
}

// ---- sender ----

// fecSender numbers one peer's frames and groups its packets into
// generations.
type fecSender struct {
	write  func(frame []byte) error // encrypts and sends one frame
	encode func(sources [][]byte, c []byte) []byte
	stats  *FECStats

	mu      sync.Mutex
	seq     uint16
	gen     uint32
	sources [][]byte
	bytes   int
	timer   *time.Timer
	closed  bool

	jobs   []fecJob // for the coding goroutine, which runs while coding is set
	coding bool
	unsent int // repairs of closed generations that have no number yet

	// For top-ups, see fec_deficit_ut.go.
	kept       []*fecKept // the latest generations, without gaps
	run        int        // bytes sent without a pause
	lastSource time.Time
	tail       bool // the timer is to call tailLocked
}

// fecJob is a closed generation whose repairs are still to be made.
type fecJob struct {
	gen     uint32
	sources [][]byte
	seed    int // of the first repair
	repairs int
	kept    *fecKept // nil if it is not kept
}

// fecEncode is what new senders code with; a test replaces it to be as slow as
// a small server.
var fecEncode = fec.Encode

func newFECSender(write func([]byte) error, stats *FECStats) *fecSender {
	s := &fecSender{write: write, encode: fecEncode, stats: stats}
	s.timer = time.AfterFunc(time.Hour, s.flush)
	s.timer.Stop()
	return s
}

func (s *fecSender) send(p []byte) error {
	protect := len(p) >= fecMinProtected
	report := s.stats.reportDue.Swap(false)
	body := fecPrefix
	if report {
		body += fecReportSize
	}
	header := body
	if protect {
		header += fecSourceBody
	}
	frame := make([]byte, header+len(p))
	frame[0] = fecPlainFrame
	if protect {
		frame[0] = fecSourceFrame
	}
	if report {
		frame[0] |= fecReportFlag
		binary.BigEndian.PutUint32(frame[fecPrefix:], s.stats.measured.Load())
	}
	copy(frame[header:], p)
	var job fecJob
	s.mu.Lock()
	binary.BigEndian.PutUint16(frame[1:], s.seq)
	s.seq++
	if protect {
		binary.BigEndian.PutUint32(frame[body:], s.gen)
		frame[body+4] = byte(len(s.sources))
		s.sources = append(s.sources, frame[header:])
		s.bytes += len(p)
		s.sourceLocked(time.Now(), len(p))
		if len(s.sources) >= fecMaxSources {
			job = s.closeLocked()
		} else if !s.closed {
			s.timer.Reset(fecQuiet)
		}
	}
	s.mu.Unlock()
	if protect {
		s.stats.SourcesSent.Add(1)
	} else {
		s.stats.PlainSent.Add(1)
	}
	err := s.write(frame)
	s.sendRepairs(job)
	return err
}

// sendTally tells the peer this end's counters.
func (s *fecSender) sendTally(t *fecTally) {
	frame := t.append(append(make([]byte, 0, 64), fecTallyFrame, 0, 0))
	frame = binary.BigEndian.AppendUint32(frame, fecFeatures)
	s.mu.Lock()
	binary.BigEndian.PutUint16(frame[1:], s.seq)
	s.seq++
	s.mu.Unlock()
	_ = s.write(frame)
}

func (s *fecSender) flush() {
	s.mu.Lock()
	var job fecJob
	switch {
	case s.closed:
	case s.tail && len(s.sources) == 0:
		s.tail = false
		s.tailLocked(time.Now())
	default:
		job = s.closeLocked()
		if s.tailDueLocked(time.Now()) {
			s.tail = true
			s.timer.Reset(fecTailQuiet - fecQuiet)
		}
	}
	s.mu.Unlock()
	s.sendRepairs(job)
}

// sendRepairs makes the repairs of one generation and sends each as it is
// ready. They are numbered only then: a number that waited while the next
// generation's sources went out would count as lost.
func (s *fecSender) sendRepairs(job fecJob) {
	k := len(job.sources)
	for i := range job.repairs {
		seed := job.seed + i
		if i == job.repairs-1 {
			seed |= fecLastRepair
		}
		coded := s.encode(job.sources, fec.Coefficients(job.gen, uint16(seed), k))
		frame := make([]byte, fecPrefix+fecRepairBody+len(coded))
		frame[0] = fecRepairFrame
		binary.BigEndian.PutUint32(frame[fecPrefix:], job.gen)
		frame[fecPrefix+4] = byte(k)
		binary.BigEndian.PutUint16(frame[fecPrefix+5:], uint16(seed))
		copy(frame[fecPrefix+fecRepairBody:], coded)
		s.mu.Lock()
		binary.BigEndian.PutUint16(frame[1:], s.seq)
		if g := job.kept; g != nil {
			g.last = s.seq
			g.unsent--
		}
		s.seq++
		s.unsent--
		s.mu.Unlock()
		if s.write(frame) == nil {
			s.stats.RepairsSent.Add(1)
		}
	}
}

// runJobs codes the generations set aside, oldest first, until none is left.
func (s *fecSender) runJobs() {
	for {
		s.mu.Lock()
		if len(s.jobs) == 0 {
			s.jobs, s.coding = nil, false
			s.mu.Unlock()
			return
		}
		job := s.jobs[0]
		s.jobs = s.jobs[1:]
		s.mu.Unlock()
		s.sendRepairs(job)
	}
}

// loss is the packed share repairs are sized by: the peer's report, or
// before one, what this end measures on the other direction.
func (s *fecSender) loss() uint32 {
	if v := s.stats.told.Load(); v != 0 {
		return v
	}
	if v := s.stats.measured.Load(); v&0xffff >= lossRecent {
		return v
	}
	return 0
}

// closeLocked ends the open generation. The repairs of a large one are left
// to the coding goroutine, unless too many wait there already; those of any
// other are returned, for the caller to send once it has let go of the lock.
func (s *fecSender) closeLocked() fecJob {
	k := len(s.sources)
	if k == 0 {
		return fecJob{}
	}
	target := fecSure
	if s.bytes <= fecSmall {
		target = fecCertain
	}
	loss, now := sizedLoss(s.loss()), time.Now()
	ahead := s.aheadLocked(k, now)
	if ahead {
		loss, _ = unpackLoss(s.loss())
		target = fecAhead
	}
	job := fecJob{gen: s.gen, sources: s.sources, repairs: fec.RepairsFor(k, loss, target)}
	job.kept = s.keepLocked(job, now, ahead)
	s.stats.Generations.Add(1)
	s.gen++
	s.sources = nil
	s.bytes = 0
	aside := k*job.repairs > fecInline && s.unsent+job.repairs <= fecMaxUnsent
	s.unsent += job.repairs
	if !aside {
		return job
	}
	s.asideLocked(job)
	return fecJob{}
}

// asideLocked leaves a job to the coding goroutine.
func (s *fecSender) asideLocked(job fecJob) {
	s.jobs = append(s.jobs, job)
	if !s.coding {
		s.coding = true
		go s.runJobs()
	}
}

func (s *fecSender) close() {
	s.mu.Lock()
	s.closed = true
	s.timer.Stop()
	s.mu.Unlock()
}

// ---- receiver ----

// fecReceiver decodes one peer's generations and measures its loss. Not
// safe for concurrent use.
type fecReceiver struct {
	stats    *FECStats
	memory   *fecMemory // nil on the server
	arrivals fecArrivals
	tallied  time.Time // when the last tally was due
	fresh    bool      // anything but a tally arrived since
	gens     map[uint32]*fecGeneration
	order    []uint32

	// For top-ups, see fec_deficit_ut.go.
	tallies   int       // sent so far
	frames    uint64    // received so far
	newest    uint32    // the latest generation seen
	ended     bool      // a batch of repairs ended since the last report
	scanned   time.Time // when shortReport last looked
	asked     []fecHeld // of the peer's last report, for serve
	askedHigh uint16
}

func newFECReceiver(stats *FECStats, memory *fecMemory) *fecReceiver {
	r := &fecReceiver{stats: stats, memory: memory, gens: make(map[uint32]*fecGeneration)}
	if memory != nil {
		if v := memory.down.Load(); v != 0 {
			share, _ := unpackLoss(v)
			r.arrivals.est.share, r.arrivals.est.seen = share, lossHint
			stats.measured.Store(packLoss(share, lossHint))
			stats.reportDue.Store(true)
		}
		if v := memory.up.Load(); v != 0 {
			share, _ := unpackLoss(v)
			stats.told.Store(packLoss(share, lossHint))
		}
	}
	return r
}

func (r *fecReceiver) decoder(gen uint32) *fecGeneration {
	d, ok := r.gens[gen]
	if ok {
		d.last = r.frames
		return d
	}
	keep := fecKeepGenerations
	if r.deficits() {
		keep = fecKeepDeficit
	}
	if len(r.order) > 0 && uint64(gen)+uint64(keep) < uint64(r.order[len(r.order)-1]) {
		return nil // too old
	}
	d = &fecGeneration{Decoder: fec.NewDecoder(), last: r.frames}
	r.gens[gen] = d
	r.order = append(r.order, gen)
	r.newest = max(r.newest, gen)
	for len(r.order) > keep {
		r.retire(r.gens[r.order[0]])
		delete(r.gens, r.order[0])
		r.order = r.order[1:]
	}
	return d
}

// retire counts what a generation still lacks when it is given up.
func (r *fecReceiver) retire(d *fecGeneration) {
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
	every := fecTallyEvery
	if r.tallies < fecGreets && !r.stats.answers.Load() {
		every = fecGreetEvery
	}
	if !r.fresh || now.Sub(r.tallied) < every {
		return nil
	}
	r.tallied, r.fresh = now, false
	r.tallies++
	t := r.arrivals.tally
	t.rebuilt = uint32(r.stats.Rebuilt.Load())
	r.stats.received.Store(&t)
	return &t
}

// receive takes one decrypted frame and returns the QUIC packet it carries
// (nil for a repair or a bad frame) and the packets it let the receiver
// rebuild. Returned slices are copies.
func (r *fecReceiver) receive(frame []byte) (packet []byte, rebuilt [][]byte) {
	if len(frame) <= fecPrefix {
		return nil, nil
	}
	kind := frame[0] &^ fecReportFlag
	if kind < fecSourceFrame || kind > fecShortFrame {
		return nil, nil
	}
	if r.stats.trace {
		r.stats.rx.add(frame[0], len(frame)+meowOverhead)
	}
	r.fresh = r.fresh || kind < fecTallyFrame
	r.frames++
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
	}
	if r.arrivals.arrive(binary.BigEndian.Uint16(frame[1:])) {
		v := packLoss(r.arrivals.est.share, r.arrivals.est.seen)
		r.stats.measured.Store(v)
		r.stats.reportDue.Store(true)
		if r.memory != nil {
			r.memory.down.Store(v)
		}
	}
	switch kind {
	case fecTallyFrame:
		if t := new(fecTally); t.parse(body) {
			r.stats.peer.Store(t)
			if more := body[4*len(t.fields()):]; len(more) >= 4 && binary.BigEndian.Uint32(more)&fecAnswers != 0 {
				r.stats.answers.Store(true)
			}
		}
		return nil, nil
	case fecShortFrame:
		r.readShort(body)
		return nil, nil
	case fecPlainFrame:
		if len(body) == 0 {
			return nil, nil
		}
		return append([]byte(nil), body...), nil
	case fecSourceFrame:
		if len(body) <= fecSourceBody {
			return nil, nil
		}
		r.stats.SourcesReceived.Add(1)
		packet = append([]byte(nil), body[fecSourceBody:]...)
		if d := r.decoder(binary.BigEndian.Uint32(body)); d != nil && !d.Done() {
			got, _ := d.AddSource(int(body[4]), packet)
			rebuilt = r.collect(got)
			d.release()
		}
		return packet, rebuilt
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
		seed := binary.BigEndian.Uint16(body[5:])
		coded := append([]byte(nil), body[fecRepairBody:]...)
		got, _ := d.AddRepair(k, fec.Coefficients(gen, seed, k), coded)
		if seed&fecLastRepair != 0 {
			d.ended, r.ended = true, true
		}
		d.release()
		return nil, r.collect(got)
	}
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
	c.stats.trace = trace
	c.sender = newFECSender(func(frame []byte) error {
		return c.codec.Encode(frame, func(d []byte) error {
			n, err := conn.Write(d)
			if c.stats.trace {
				c.stats.wrote(frame[0], len(d), n, err)
			}
			if frame[0]&^fecReportFlag == fecRepairFrame && err == nil {
				c.limiter.Repair(uint64(len(d)) + header)
			}
			return err
		})
	}, &c.stats)
	c.recv = newFECReceiver(&c.stats, memory)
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
		c.recv.serve(c.sender, time.Now())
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

	limiter *congestion.RateLimiter // repairs are charged to it; nil: no cap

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

func newFECServerConn(conn net.PacketConn, password string, trace bool) *fecServerConn {
	raisePathBuffers(conn)
	return &fecServerConn{PacketConn: conn, trace: trace, codec: newMeowCodec(password, true), peers: make(map[string]*fecPeer), buf: make([]byte, meowMaxDatagram+64)}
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
		p.stats.trace = c.trace
		header := ipUDPHeader(addr)
		p.sender = newFECSender(func(frame []byte) error {
			return c.codec.Encode(frame, func(d []byte) error {
				n, err := c.PacketConn.WriteTo(d, addr)
				if p.stats.trace {
					p.stats.wrote(frame[0], len(d), n, err)
				}
				if frame[0]&^fecReportFlag == fecRepairFrame && err == nil {
					c.limiter.Repair(uint64(len(d)) + header)
				}
				return err
			})
		}, &p.stats)
		p.recv = newFECReceiver(&p.stats, nil)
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
		peer := c.peer(addr)
		packet, rebuilt := peer.recv.receive(plain)
		peer.recv.serve(peer.sender, time.Now())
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
