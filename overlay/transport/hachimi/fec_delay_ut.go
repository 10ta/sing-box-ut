package hachimi

// How long frames take to the peer. The receiver tells the sender when, by its
// own clock, a frame of data arrived; less the time it left, by the sender's
// clock, that is the time on the way and the difference of the clocks, and
// what varies in it is the queue in this one direction (congestion.Delays). A
// round trip has the queue of the way back in it too.
//
//	arrival (0x07): sequence u16 of the frame | clock u32, microseconds
//
// Sent only to a peer that says it reads them (fecReadsArrivals), while data
// comes in, and at most every fecArrivalEvery.

import (
	"encoding/binary"
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/congestion"
)

const (
	fecArrivalFrame  = 0x07
	fecReadsArrivals = 1 << 1 // an ability, as fecReadsWindows

	fecArrivalSize  = 2 + 4
	fecArrivalEvery = 20 * time.Millisecond
	// Frames whose time the sender keeps: every fecTimedStep-th.
	fecTimedStep = 8
	fecTimed     = 2048
)

var fecClockStart = time.Now()

// fecClock is this end's clock, which wraps after 71 minutes. Never 0.
func fecClock(now time.Time) uint32 {
	return max(uint32(now.Sub(fecClockStart).Microseconds()), 1)
}

// fecDelays is the sender's side for one path.
type fecDelays struct {
	congestion.Delays
	left    []uint32 // when frames left, 0: unknown; guarded by the sender's lock
	started bool     // read side, as is first
	first   uint32
}

// leave notes when a frame of data leaves.
func (d *fecDelays) leave(seq uint16, now time.Time) {
	if seq%fecTimedStep == 0 {
		if d.left == nil {
			d.left = make([]uint32, fecTimed)
		}
		d.left[seq/fecTimedStep%fecTimed] = fecClock(now)
	}
}

// arrived takes what the peer says of one that left then.
func (d *fecDelays) arrived(left, clock uint32, now time.Time) {
	delay := clock - left
	if !d.started {
		d.started, d.first = true, delay
	}
	d.Add(now, time.Duration(int32(delay-d.first))*time.Microsecond)
}

// told handles an arrival frame.
func (s *fecSender) told(body []byte, now time.Time) {
	if len(body) < fecArrivalSize {
		return
	}
	seq := binary.BigEndian.Uint16(body)
	if seq%fecTimedStep != 0 {
		return
	}
	s.mu.Lock()
	left := uint32(0)
	if s.stats.delays.left != nil {
		left = s.stats.delays.left[seq/fecTimedStep%fecTimed]
	}
	s.mu.Unlock()
	if left != 0 {
		s.stats.delays.arrived(left, binary.BigEndian.Uint32(body[2:]), now)
	}
}

// fecLatest is the receiver's side: the last frame of data to report.
type fecLatest struct {
	seq  uint16
	at   time.Time // zero: reported
	sent time.Time
}

func (l *fecLatest) note(seq uint16, size int) {
	if seq%fecTimedStep == 0 && size >= fecSmall {
		l.seq, l.at = seq, time.Now()
	}
}

// sendArrival reports a frame that has not been reported.
func (s *fecSender) sendArrival(l *fecLatest) {
	if l.at.IsZero() || !s.stats.arrivals.Load() || l.at.Sub(l.sent) < fecArrivalEvery {
		return
	}
	s.mu.Lock()
	frame := s.headLocked(fecArrivalFrame, fecArrivalSize)
	s.mu.Unlock()
	frame = binary.BigEndian.AppendUint16(frame, l.seq)
	frame = binary.BigEndian.AppendUint32(frame, fecClock(l.at))
	l.sent, l.at = l.at, time.Time{}
	_ = s.write(frame)
}

// answer sends the peer what is due after a frame of it was read.
func (s *fecSender) answer(r *fecReceiver) {
	s.sendArrival(&r.latest)
	if t := r.dueTally(time.Now()); t != nil {
		s.sendTally(t)
	}
}

// fecStatsOf returns the counters of a client's path; nil without FEC.
func fecStatsOf(conn any) *FECStats {
	if c, ok := conn.(*fecClientConn); ok {
		return &c.stats
	}
	return nil
}

// delaysOf returns the queue account of a client's path; nil without FEC.
func delaysOf(conn any) func() *congestion.Delays {
	stats := fecStatsOf(conn)
	if stats == nil {
		return nil
	}
	return func() *congestion.Delays { return &stats.delays.Delays }
}

// delays is the same for a server's connection, whose path the client changes.
func (s *serverSession[U]) delays() func() *congestion.Delays {
	if s.fecConn == nil {
		return nil
	}
	return func() *congestion.Delays {
		if stats, ok := s.fecConn.PeerStats(s.quicConn.RemoteAddr()); ok {
			return &stats.delays.Delays
		}
		return nil
	}
}

// repairsOf returns the count of data and repairs sent on a client's path; nil
// without FEC.
func repairsOf(conn any) func() (sources, repairs uint64) {
	stats := fecStatsOf(conn)
	if stats == nil {
		return nil
	}
	return stats.sentCounts
}

// repairs is the same for a server's connection, whose path the client changes.
func (s *serverSession[U]) repairs() func() (sources, repairs uint64) {
	if s.fecConn == nil {
		return nil
	}
	return func() (sources, repairs uint64) {
		if stats, ok := s.fecConn.PeerStats(s.quicConn.RemoteAddr()); ok {
			return stats.sentCounts()
		}
		return 0, 0
	}
}

func (s *FECStats) sentCounts() (sources, repairs uint64) {
	return s.SourcesSent.Load(), s.RepairsSent.Load()
}
