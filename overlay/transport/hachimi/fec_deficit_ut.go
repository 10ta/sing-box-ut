package hachimi

import (
	"encoding/binary"
	"net"
	"slices"
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/fec"
)

// Deficit repairs: a generation that falls short gets what it is short of,
// instead of waiting for QUIC to send every packet lost of it again. A
// sender that can count on that needs fewer repairs ahead of loss: behind
// more data, a shortfall is made good before the data after it is missed.
//
//   - Each end says in its tallies that it does this (fecAnswers). Without
//     that from the peer nothing here applies, nor on a path that loses less
//     than fecDeficitLoss: there few generations have repairs, and QUIC sees
//     a loss sooner than a generation shows it.
//   - The receiver reports the generations it cannot complete and expects no
//     more frames of: how many sources and repairs it holds of each, and the
//     highest frame number it has seen (shortReport). It says so again every
//     fecShortEvery while they stay short.
//   - The sender keeps its last generations. It tops one up with what makes
//     good the shortfall with probability fecTopUp, unless frames of it were
//     still on their way when the peer wrote, at most fecTopUps times.
//   - After fecBulk bytes without a pause, full generations are supplied
//     ahead only to fecAhead. When the sender stops for fecTailQuiet, the
//     latest of them are brought up to fecSure: nothing follows them that a
//     round trip of waiting could hide behind.
//   - QUIC waits fecPatience for a packet that repairs cover (LossPatience):
//     a top-up is acknowledged some two round trips after the packet went.
const (
	fecAnswers = 1 // bit of the features a tally ends with

	fecDeficitLoss = 0.02
	fecAhead       = 0.8
	fecTopUp       = 0.97
	fecTopUps      = 2

	fecBulk            = 3 << 19 // 1.5 MiB
	fecBulkPause       = 50 * time.Millisecond
	fecTailQuiet       = 10 * time.Millisecond
	fecTailGenerations = 12

	// Generations both ends keep for top-ups. At a rate that goes through
	// them in less than fecKeepFor they would be gone when the report comes,
	// and generations are supplied to fecSure as without top-ups.
	fecKeepDeficit = 64
	fecKeepFor     = 300 * time.Millisecond

	fecShortEvery   = 25 * time.Millisecond
	fecShortReports = 16 // of one generation
	fecShortScan    = 2 * time.Millisecond
	fecShortSettled = 8 // frames after the last of a generation, once a later one began
	fecShortEntry   = 4 + 1 + 1
	fecShortEntries = 64

	// The first tallies, which carry the features, go this often until the
	// peer's have come.
	fecGreetEvery = 200 * time.Millisecond
	fecGreets     = 5

	fecPatience = 16 // eighths of a round trip on top of one

	fecLastRepair = 0x8000 // seed bit of the last repair of a batch
)

// fecFeatures goes with every tally; a test clears it to be an older version.
var fecFeatures uint32 = fecAnswers

// fecHeld is what a receiver holds of a generation it cannot complete.
type fecHeld struct {
	gen              uint32
	sources, repairs int
}

// fecLossy says whether a packed loss calls for top-ups.
func fecLossy(v uint32) bool {
	share, _ := unpackLoss(v)
	return share >= fecDeficitLoss
}

// deficits says whether this end's generations are topped up.
func (s *FECStats) deficits() bool {
	return s.answers.Load() && fecLossy(s.told.Load())
}

// patience is how long QUIC should wait for a lost packet, in eighths of a
// round trip on top of one, and the smallest packet that goes for.
func (s *FECStats) patience() (eighths uint8, size int) {
	if s.deficits() {
		return fecPatience, fecMinProtected
	}
	return 0, 0
}

// fecLossPatience is congestion.Options.LossPatience for a client's path.
func fecLossPatience(conn any) func() (uint8, int) {
	if c, ok := conn.(*fecClientConn); ok {
		return c.stats.patience
	}
	return nil
}

// lossPatience is the same for a connection of the server, wherever its
// client has moved to.
func (c *fecServerConn) lossPatience(remote func() net.Addr) func() (uint8, int) {
	return func() (uint8, int) {
		if s, ok := c.PeerStats(remote()); ok {
			return s.patience()
		}
		return 0, 0
	}
}

// ---- sender ----

// fecKept is a generation kept for top-ups. Guarded by fecSender.mu.
type fecKept struct {
	gen     uint32
	sources [][]byte
	closed  time.Time
	repairs int    // made and to be made: the next one's seed
	unsent  int    // of them, without a number yet
	last    uint16 // the number of its last frame
	topUps  int
	ahead   bool // supplied to fecAhead only
}

// sourceLocked follows how much went without a pause.
func (s *fecSender) sourceLocked(now time.Time, bytes int) {
	if now.Sub(s.lastSource) > fecBulkPause {
		s.run = 0
	}
	s.lastSource = now
	s.run += bytes
	s.tail = false
}

// aheadLocked says whether a generation of k sources closing now is supplied
// to fecAhead only.
func (s *fecSender) aheadLocked(k int, now time.Time) bool {
	return k >= fecMaxSources && s.run >= fecBulk && s.stats.deficits() &&
		(len(s.kept) < fecKeepDeficit || now.Sub(s.kept[0].closed) >= fecKeepFor)
}

// keepLocked keeps a generation that is closing, or returns nil if there is
// no use for it.
func (s *fecSender) keepLocked(job fecJob, now time.Time, ahead bool) *fecKept {
	if !s.stats.deficits() {
		s.kept = nil
		return nil
	}
	g := &fecKept{gen: job.gen, sources: job.sources, closed: now, repairs: job.repairs, unsent: job.repairs, last: s.seq - 1, ahead: ahead}
	if len(s.kept) >= fecKeepDeficit {
		s.kept[0] = nil
		s.kept = s.kept[1:]
	}
	s.kept = append(s.kept, g)
	return g
}

// moreLocked has n more repairs of a kept generation made and sent.
func (s *fecSender) moreLocked(g *fecKept, n int) {
	job := fecJob{gen: g.gen, sources: g.sources, seed: g.repairs, repairs: n, kept: g}
	g.repairs += n
	g.unsent += n
	g.ahead = false
	s.unsent += n
	s.stats.ToppedUp.Add(uint64(n))
	s.asideLocked(job)
}

// tailLocked brings the latest generations up to fecSure.
func (s *fecSender) tailLocked(now time.Time) {
	loss := sizedLoss(s.loss())
	for _, g := range s.latestLocked() {
		if !g.ahead || now.Sub(g.closed) > fecKeepFor {
			continue
		}
		if n := fec.RepairsFor(len(g.sources), loss, fecSure) - g.repairs; n > 0 {
			s.moreLocked(g, n)
		}
		g.ahead = false
	}
}

func (s *fecSender) latestLocked() []*fecKept {
	return s.kept[max(0, len(s.kept)-fecTailGenerations):]
}

// tailDueLocked says whether tailLocked would have work.
func (s *fecSender) tailDueLocked(now time.Time) bool {
	return slices.ContainsFunc(s.latestLocked(), func(g *fecKept) bool {
		return g.ahead && now.Sub(g.closed) <= fecKeepFor
	})
}

// topUp answers a peer's report: high is the highest number it had seen.
func (s *fecSender) topUp(high uint16, held []fecHeld) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || len(s.kept) == 0 || !s.stats.deficits() {
		return
	}
	loss := sizedLoss(s.loss())
	for _, h := range held {
		i := int64(h.gen) - int64(s.kept[0].gen)
		if i < 0 || i >= int64(len(s.kept)) {
			continue
		}
		g := s.kept[i]
		if g.unsent > 0 || int16(high-g.last) < 0 || g.topUps >= fecTopUps || h.sources >= len(g.sources) {
			continue
		}
		// At least one: symbols enough that do not solve are not independent.
		short := max(1, len(g.sources)-h.sources-h.repairs)
		g.topUps++
		s.moreLocked(g, short+fec.RepairsFor(short, loss, fecTopUp))
	}
}

// sendShort sends a report made by shortReport.
func (s *fecSender) sendShort(body []byte) {
	frame := append([]byte{fecShortFrame, 0, 0}, body...)
	s.mu.Lock()
	binary.BigEndian.PutUint16(frame[1:], s.seq)
	s.seq++
	s.mu.Unlock()
	_ = s.write(frame)
}

// ---- receiver ----

// fecGeneration is one the receiver collects.
type fecGeneration struct {
	*fec.Decoder
	last     uint64 // of the receiver's frames, the last one of this generation
	ended    bool   // the last repair of a batch arrived
	reports  int
	reported time.Time
}

// release lets go of a complete generation's packets.
func (g *fecGeneration) release() {
	if g.Done() {
		g.Release()
	}
}

func (r *fecReceiver) deficits() bool {
	return r.stats.answers.Load() && fecLossy(r.stats.measured.Load())
}

// shortReport returns the body of a report on the generations that are short
// and not to be completed by what is on its way, or nil.
func (r *fecReceiver) shortReport(now time.Time) []byte {
	if !r.ended && now.Sub(r.scanned) < fecShortScan || !r.deficits() {
		return nil
	}
	r.ended, r.scanned = false, now
	var body []byte
	for _, gen := range r.order {
		g := r.gens[gen]
		if g.Done() || g.reports >= fecShortReports || now.Sub(g.reported) < fecShortEvery {
			continue
		}
		if !g.ended && (gen >= r.newest || r.frames-g.last < fecShortSettled) {
			continue
		}
		if n, _ := g.Missing(); n <= 0 {
			continue
		}
		g.reports++
		g.reported = now
		sources, repairs := g.Held()
		if body == nil {
			body = binary.BigEndian.AppendUint16(make([]byte, 0, 2+4*fecShortEntry), uint16(r.arrivals.high))
		}
		body = binary.BigEndian.AppendUint32(body, gen)
		body = append(body, byte(sources), byte(min(repairs, 255)))
		if len(body) >= 2+fecShortEntries*fecShortEntry {
			break
		}
	}
	return body
}

// readShort reads a peer's report, for serve to answer.
func (r *fecReceiver) readShort(body []byte) {
	if len(body) < 2 {
		return
	}
	r.askedHigh = binary.BigEndian.Uint16(body)
	for body = body[2:]; len(body) >= fecShortEntry; body = body[fecShortEntry:] {
		r.asked = append(r.asked, fecHeld{binary.BigEndian.Uint32(body), int(body[4]), int(body[5])})
	}
}

// serve sends what the frame just received calls for: a tally, a report on
// short generations, top-ups of the peer's.
func (r *fecReceiver) serve(s *fecSender, now time.Time) {
	if t := r.dueTally(now); t != nil {
		s.sendTally(t)
	}
	if body := r.shortReport(now); body != nil {
		s.sendShort(body)
	}
	if len(r.asked) > 0 {
		s.topUp(r.askedHigh, r.asked)
		r.asked = r.asked[:0]
	}
}
