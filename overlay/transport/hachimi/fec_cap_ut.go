package hachimi

// The FEC layer's side of congestion.SelfCap: at what rate the frames left that
// the peer's counters are about.

import (
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/congestion"
)

const (
	fecMarkStep = 32                    // frames between marks
	fecMarks16  = 1 << 16 / fecMarkStep // as far back as sequence numbers tell apart
	// A longer pause between frames is the application's.
	fecMarkPause = 20 * time.Millisecond
	// A peer from before fecTallySoon counts every two seconds. On a fast path
	// that is too late to steer by.
	fecMarkLate = time.Second
)

// fecMarks remembers when frames left.
type fecMarks struct {
	bytes uint64
	busy  time.Duration // without the pauses
	last  time.Time
	ring  [fecMarks16]fecMark
}

type fecMark struct {
	number, bytes uint64
	busy          time.Duration
	at            time.Time
}

// markLocked books the next frame, by the length of its body.
func (s *fecSender) markLocked(body int) {
	number := s.number
	s.number++
	m := s.marks
	if m == nil {
		m = new(fecMarks)
		s.marks = m
	}
	now := time.Now()
	if !m.last.IsZero() {
		m.busy += min(now.Sub(m.last), fecMarkPause)
	}
	m.last = now
	if number%fecMarkStep == 0 {
		m.ring[number/fecMarkStep%fecMarks16] = fecMark{number, m.bytes, m.busy, now}
	}
	m.bytes += uint64(body) + fecPrefix + meowOverhead + 28
}

// of finds the mark at or before a frame. The peer counts from the first frame
// that reached it, a few at most after the first.
func (m *fecMarks) of(frame uint64) (fecMark, bool) {
	mark := m.ring[frame/fecMarkStep%fecMarks16]
	return mark, !mark.at.IsZero() && mark.number == frame-frame%fecMarkStep
}

// judge hands the peer's counters to the cap once they are about enough frames.
func (s *fecSender) judge(t *fecTally, now time.Time) {
	last := s.judged
	frames := int(int32(t.arrived + t.lost - last.arrived - last.lost))
	if frames >= 0 && frames < congestion.SelfCapFrames {
		return
	}
	s.judged = *t
	if last.arrived+last.lost == 0 {
		// Startup went from nothing to too much in it. The mean of that looks
		// like a path that loses some by itself.
		return
	}
	s.mu.Lock()
	var from, to fecMark
	var known, until bool
	if s.marks != nil {
		from, known = s.marks.of(uint64(last.arrived + last.lost))
		to, until = s.marks.of(uint64(t.arrived + t.lost))
	}
	s.mu.Unlock()
	if frames < 0 || !known || !until || to.busy <= from.busy || frames > 4*congestion.SelfCapFrames && to.at.Sub(from.at) > fecMarkLate {
		return
	}
	lost := max(int(int32(t.lost-last.lost))-int(int32(t.late-last.late)), 0)
	s.stats.selfCap.Count(now, from.at, float64(to.bytes-from.bytes)/(to.busy-from.busy).Seconds(), frames, lost)
}

// pathCapOf returns the cap of a client's path; nil without FEC.
func pathCapOf(conn any) func() *congestion.SelfCap {
	stats := fecStatsOf(conn)
	if stats == nil {
		return nil
	}
	return func() *congestion.SelfCap { return &stats.selfCap }
}

// pathCap is the same for a server's connection, whose path the client changes.
func (s *serverSession[U]) pathCap() func() *congestion.SelfCap {
	if s.fecConn == nil {
		return nil
	}
	return func() *congestion.SelfCap {
		if stats, ok := s.fecConn.PeerStats(s.quicConn.RemoteAddr()); ok {
			return &stats.selfCap
		}
		return nil
	}
}

const (
	fecPaceMost  = 30 * time.Millisecond
	fecPaceBreak = 50 * time.Millisecond // a longer gap is no pace
)

// fecPace tells how long a silence has to be to mean that nothing follows. On
// a slow path, or under a cap, packets of one flow are further apart than
// fecTime. Each was then taken for the last one and got all the repairs that a
// last one needs, which a slow path has the least room for.
type fecPace struct {
	last time.Time
	gap  time.Duration // the longest lately
}

func (p *fecPace) sent(now time.Time) {
	gap := now.Sub(p.last)
	p.last = now
	if gap > fecPaceBreak {
		p.gap = 0
		return
	}
	p.gap = max(gap, p.gap-p.gap/8)
}

func (p *fecPace) quiet() time.Duration {
	return min(max(p.gap+p.gap/2, fecTime), fecPaceMost)
}
