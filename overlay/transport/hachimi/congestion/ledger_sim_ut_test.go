package congestion

import (
	"fmt"
	"testing"
	"time"

	"github.com/sagernet/quic-go/congestion"
)

// What happens to the path in the middle of a transfer must not leave the
// sender slow: the line is cut for a while, the path becomes longer, an upload
// fills the way that the ACKs take.
func TestHachimiPathChanges(t *testing.T) {
	const seeds, begins = 6, 20 * time.Second
	base := simPath{rate: mbps(40), buffer: mbps(40) * 0.1, oneWay: 145 * time.Millisecond}
	short := base
	short.oneWay = 30 * time.Millisecond
	type change struct {
		name  string
		path  simPath
		after time.Duration // from when 10 s are measured
		least float64       // share of the rate then, for every seed
	}
	var changes []change
	for _, cut := range []time.Duration{time.Second, 3 * time.Second, 5 * time.Second} {
		for _, loss := range []float64{0, 0.02} {
			path := base
			path.loss, path.cutFrom, path.cutUntil = loss, begins, begins+cut
			changes = append(changes, change{fmt.Sprintf("cut for %v, loss %.0f%%", cut, loss*100), path, begins + cut, 0.8})
		}
	}
	longer := short
	longer.longerAt, longer.longerBy = begins, 150*time.Millisecond
	changes = append(changes, change{"150 ms longer", longer, begins, 0.85})
	beside := short
	beside.wayBack = func(now time.Duration) time.Duration { // fills and drains
		return 40 * time.Millisecond * (now % (3 * time.Second)) / (3 * time.Second)
	}
	changes = append(changes, change{"upload beside it", beside, begins, 0.85})
	for _, c := range changes {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for seed := range seeds {
				path := c.path
				path.seed = int64(seed)
				shift := time.Duration(seed) * 313 * time.Millisecond // to every phase of the gain cycle
				if path.cutUntil > 0 {
					path.cutFrom += shift
					path.cutUntil += shift
				}
				if path.longerAt > 0 {
					path.longerAt += shift
				}
				start := c.after + shift
				var b *bbrSender
				var from, to congestion.ByteCount
				path.onAck = func(now time.Duration) {
					acked := b.sampler.TotalBytesAcked()
					if now < start {
						from = acked
					}
					if now < start+10*time.Second {
						to = acked
					}
				}
				runSim(path, start+11*time.Second, []func() congestion.CongestionControlEx{func() congestion.CongestionControlEx {
					b = NewSender(simPacketSize, Options{}).(*bbrSender)
					return b
				}})
				share := float64(to-from) / 10 / path.rate
				t.Logf("seed %d: %.1f%% of the rate", seed, 100*share)
				if share < c.least {
					t.Errorf("seed %d: %.1f%% of the rate afterwards, want %.0f%%", seed, 100*share, 100*c.least)
				}
			}
		})
	}
}
