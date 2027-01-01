package congestion

import (
	"testing"
	"time"
)

func TestPathSpeed(t *testing.T) {
	const ms = time.Millisecond
	now := time.Now()
	p := new(PathSpeed)
	if _, ok := p.recall(now, 100*ms); ok {
		t.Fatal("a speed from nowhere")
	}
	if p.Loss() != 0 {
		t.Fatal("a loss from nowhere")
	}
	p.store(now, 1000, 100*ms, 7)
	if p.Loss() != 7 {
		t.Fatal("the loss is gone")
	}
	for _, c := range []struct {
		later time.Duration
		rtt   time.Duration
		ok    bool
	}{{time.Minute, 100 * ms, true}, {time.Minute, 190 * ms, true}, {time.Minute, 210 * ms, false}, {time.Minute, 40 * ms, false}, {time.Hour, 100 * ms, false}} {
		if rate, ok := p.recall(now.Add(c.later), c.rtt); ok != c.ok || ok && rate != 1000 {
			t.Errorf("after %v at %v: %v, %v", c.later, c.rtt, rate, ok)
		}
	}
	var places PathSpeeds
	first := places.Of(0)
	if places.Of(0) != first || places.Of(1) == first {
		t.Fatal("places mixed up")
	}
	for i := range 3 * pathSpeedMost {
		places.Of(i)
	}
	if n := len(places.places); n > pathSpeedMost {
		t.Fatalf("%d places kept", n)
	}
}

func TestResume(t *testing.T) {
	const ms = time.Millisecond
	start := func(speed *PathSpeed) *bbrSender {
		b := NewSender(1350, Options{Speed: speed}).(*bbrSender)
		b.SetRTTStatsProvider(&simRTT{smoothed: 100 * ms, min: 100 * ms})
		return b
	}
	plain := start(nil)
	known := func(megabits int64, rtt time.Duration) *bbrSender {
		p := new(PathSpeed)
		p.store(time.Now(), Bandwidth(megabits*1e6), rtt, 0)
		return start(p)
	}
	// Half of 100 Mbit/s for 100 ms.
	if b := known(100, 100*ms); b.congestionWindow != 625000 || b.PacingRate() < 50e6 {
		t.Errorf("window %d at %v", b.congestionWindow, b.PacingRate())
	}
	for name, b := range map[string]*bbrSender{"nothing known": start(new(PathSpeed)), "a slow path": known(4, 100*ms), "another path": known(100, 300*ms)} {
		if b.congestionWindow != plain.congestionWindow || b.PacingRate() != plain.PacingRate() {
			t.Errorf("%s: window %d at %v, want %d at %v", name, b.congestionWindow, b.PacingRate(), plain.congestionWindow, plain.PacingRate())
		}
	}
}
