package congestion

import (
	"math/rand"
	"testing"
	"time"
)

// capPath is a path that loses some frames at random and drops what exceeds
// its speed. The sender sends at full speed or at its cap.
func capPath(c *SelfCap, speed, own, want float64, seconds float64, seed int64) (arrived, crowded float64) {
	const size = 1400.0
	random := rand.New(rand.NewSource(seed))
	start := time.Unix(1e9, 0)
	now, from, bucket := 0.0, 0.0, 0.0
	frames, lost, got, full := 0, 0, 0.0, 0.0
	for now < seconds {
		rate := want
		if c.rate > 0 {
			rate = min(rate, c.rate)
		}
		step := size / rate
		now += step
		bucket = min(bucket+speed*step, max(speed*0.005, 3*size))
		frames++
		settled := now > seconds/4
		switch {
		case random.Float64() < own:
			lost++
		case bucket < size:
			lost++
			if settled {
				full++
			}
		default:
			bucket -= size
			if settled {
				got++
			}
		}
		if frames >= SelfCapFrames && now-from >= 0.2 {
			at := func(s float64) time.Time { return start.Add(time.Duration(s * 1e9)) }
			c.Count(at(now), at(from), float64(frames)*size/(now-from), frames, lost)
			from, frames, lost = now, 0, 0
		}
	}
	return got * size / (seconds * 3 / 4), full / (got + full)
}

func TestSelfCap(t *testing.T) {
	const mbps = 1e6 / 8
	for _, speed := range []float64{2, 8, 50} {
		for _, own := range []float64{0, 0.13, 0.2, 0.3} {
			for seed := range int64(3) {
				// Twice as fast as the path.
				arrived, crowded := capPath(new(SelfCap), speed*mbps, own, 2*speed*mbps, 40, seed)
				if arrived < 0.85*speed*mbps || crowded > 0.2 {
					t.Errorf("%v Mbit/s losing %.0f%%: %.1f Mbit/s arrived, %.0f%% crowded out", speed, own*100, arrived/mbps, crowded*100)
				}
				// Slower than the path: whatever it loses, no cap stays.
				c := new(SelfCap)
				arrived, _ = capPath(c, speed*mbps, own, 0.8*speed*mbps, 40, seed)
				if least := 0.95 * 0.8 * (1 - own) * speed * mbps; arrived < least {
					t.Errorf("%v Mbit/s losing %.0f%%, not full: %.1f Mbit/s arrived, want %.1f", speed, own*100, arrived/mbps, least/mbps)
				}
			}
		}
	}
}
