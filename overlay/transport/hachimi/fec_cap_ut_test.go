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
	stats := new(FECStats)
	s := newFECSender(func([]byte) error { return nil }, stats)
	defer s.close()
	s.judge(&fecTally{arrived: 300}, time.Now()) // off
	if s.judged.arrived != 0 {
		t.Fatal("judged while off")
	}
	s.mu.Lock()
	s.markLocked(100)
	s.mu.Unlock()
	if s.marks != nil || s.number != 1 {
		t.Fatal("marks while off, or a frame not counted")
	}
}
