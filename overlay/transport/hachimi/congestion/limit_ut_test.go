package congestion

import (
	"testing"
	"time"

	"github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/quic-go/monotime"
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

// Allowed to send, a sender waits for data, or for credit if a Write waits.
func TestLimitFlow(t *testing.T) {
	at := func(ms int) monotime.Time { return simEpoch.Add(time.Duration(ms) * time.Millisecond) }
	var c limitClock
	c.set(at(0), LimitData)
	c.setWriting(at(10), true)
	c.set(at(30), LimitPacing)
	c.set(at(70), LimitData)
	c.setWriting(at(150), false)
	want := Limits{LimitData: 20 * time.Millisecond, LimitPacing: 40 * time.Millisecond, LimitFlow: 100 * time.Millisecond}
	if got := c.read(at(160)); got != want {
		t.Fatalf("%v, want %v", got, want)
	}
	(*limitClock)(nil).setWriting(at(0), true)
	SetWriting(nil, true)
}
