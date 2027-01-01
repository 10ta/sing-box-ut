package hachimi

import (
	"testing"
	"time"
)

func TestFECPace(t *testing.T) {
	now := time.Now()
	var p fecPace
	send := func(n int, gap time.Duration) time.Duration {
		for range n {
			now = now.Add(gap)
			p.sent(now)
		}
		return p.quiet()
	}
	for _, c := range []struct {
		n    int
		gap  time.Duration
		want time.Duration
	}{
		{1, time.Second, fecTime},                          // alone
		{20, 100 * time.Microsecond, fecTime},              // a fast flow
		{20, 10 * time.Millisecond, 15 * time.Millisecond}, // a slow one
		{20, 40 * time.Millisecond, fecPaceMost},           // at most
		{60, 100 * time.Microsecond, fecTime},              // fast again
		{20, 10 * time.Millisecond, 15 * time.Millisecond},
		{1, time.Second, fecTime}, // a keystroke after a pause
	} {
		if got := send(c.n, c.gap); got != c.want {
			t.Errorf("%d packets %v apart: quiet after %v, want %v", c.n, c.gap, got, c.want)
		}
	}
}

// The peer's counters are matched with the time and the bytes of the frames
// they are about.
func TestFECJudge(t *testing.T) {
	for _, c := range []struct {
		name   string
		every  time.Duration // between counts of 2000 frames
		early  uint32        // lost of the first
		lost   uint32        // and of the second
		capped bool
	}{
		{"nothing lost", 200 * time.Millisecond, 0, 0, false},
		{"half lost", 200 * time.Millisecond, 0, 1000, true},
		{"half lost, told late", 2 * time.Second, 0, 1000, false},
		{"lost from the start", 200 * time.Millisecond, 500, 620, true},
	} {
		stats := new(FECStats)
		s := newFECSender(func([]byte) error { return nil }, stats)
		told := new(fecTally)
		for round := range 2 {
			s.mu.Lock()
			for range 2000 {
				s.markLocked(1400)
			}
			// As if they had left evenly.
			for i := range s.marks.ring {
				if m := &s.marks.ring[i]; !m.at.IsZero() && m.number >= uint64(round)*2000 {
					share := c.every * time.Duration(m.number) / 2000
					m.at, m.busy = time.Unix(0, 0).Add(share), share
				}
			}
			s.mu.Unlock()
			if round == 1 {
				told = &fecTally{arrived: told.arrived + 2000 - c.lost - 32, lost: told.lost + c.lost}
			} else {
				told = &fecTally{arrived: 1984 - c.early, lost: c.early}
			}
			s.judge(told, time.Now())
		}
		if _, capped := stats.selfCap.Loss(); capped != c.capped {
			t.Errorf("%s: capped %v, want %v", c.name, capped, c.capped)
		}
		s.close()
	}
}
