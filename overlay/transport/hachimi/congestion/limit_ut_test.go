package congestion

import (
	"testing"
	"time"

	"github.com/sagernet/quic-go/congestion"
)

func TestLimits(t *testing.T) {
	const duration = 20 * time.Second
	path := simPath{rate: mbps(40), buffer: mbps(40) * 0.2, oneWay: 47 * time.Millisecond}
	bursts := path
	bursts.bulkUntil, bursts.burstEvery, bursts.burstBytes = time.Second, 400*time.Millisecond, 100_000
	for _, test := range []struct {
		name    string
		path    simPath
		options Options
		want    []int
	}{
		{"no data", bursts, Options{}, []int{LimitData}},
		{"small window", path, Options{Tuning: Tuning{CwndGain: 0.2}}, []int{LimitWindow}},
		// The estimate settles at the cap, so the pacer takes over from the limiter.
		{"max_mbps", path, Options{Limiter: NewRateLimiter(uint64(mbps(10)))}, []int{LimitPacing, LimitCap}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var b *bbrSender
			test.options.Trace = true
			runSim(test.path, duration, []func() congestion.CongestionControlEx{func() congestion.CongestionControlEx {
				b = NewSender(simPacketSize, test.options).(*bbrSender)
				return b
			}})
			limits := b.h.limits.read(simEpoch.Add(duration))
			t.Log(limits)
			if total := limits.Total(); total < duration-time.Second || total > duration {
				t.Errorf("the reasons cover %v of %v", total, duration)
			}
			var wanted time.Duration
			for _, reason := range test.want {
				wanted += limits[reason]
			}
			if wanted < duration/2 {
				t.Errorf("%v of %v for the reason that holds", wanted, duration)
			}
		})
	}
	if limits := LimitsOf(NewSender(simPacketSize, Options{})); limits != (Limits{}) {
		t.Fatal("counted without Options.Trace: ", limits)
	}
}
