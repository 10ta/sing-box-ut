package congestion

import (
	"math"
	"time"

	"github.com/sagernet/quic-go/monotime"
)

// Loss that the FEC layer makes up for.
//
// Packets rebuilt from repairs are acknowledged like any other: BBR sees that
// everything it sent was delivered, whatever the path dropped. Without
// max_mbps, where nothing else counts repairs, a full path with a short queue
// then looks like a lossy one: its drops call for repairs, which make it
// fuller, while the estimate holds. The round trip does not show it either,
// for want of a queue.
//
// The peer reports the loss of all frames. Loss that comes from sending too
// much goes when less is sent, loss of the path stays. So when more is lost
// than the path's own loss, the sender tries it out: it lowers the estimate by
// the excess, once, and looks again some round trips later. Did the loss go,
// the lower estimate was right; did it stay, it is the path's own from then
// on, and the old estimate returns.

const (
	hiddenLossFrames = 64   // the report must rest on so many
	hiddenLossMargin = 0.05 // and exceed the path's own loss by this and two standard errors
	hiddenLossRounds = 2    // in a row
	hiddenLossTest   = 4    // rounds until the effect shows in the reports
	hiddenLossLeast  = 0.7  // of the estimate, left by one step
)

type hiddenLoss struct {
	told  func() (rate float64, frames int) // what the peer reports; nil: off
	known bool
	own   float64 // of the path
	kept  float64 // of a sample, less what it cost in excess loss
	asked monotime.Time

	over    int // rounds in a row with more
	testing int // rounds left
	was     struct {
		estimate Bandwidth
		rate     float64
		kept     float64
	}
}

// excess returns the loss reported and what it leaves of a delivery rate, 1
// when it is the path's own.
func (l *hiddenLoss) excess() (rate, kept float64, ok bool) {
	rate, frames := l.told()
	if frames < hiddenLossFrames {
		return 0, 1, false
	}
	if !l.known || rate-l.own <= hiddenLossMargin+2*math.Sqrt(rate*(1-rate)/float64(frames)) {
		return rate, 1, true
	}
	return rate, max((1-rate)/(1-l.own), hiddenLossLeast), true
}

// hiddenSampleUT is a sample of the delivery rate less its excess loss, so
// that a probe which only overflowed the path does not raise the estimate.
func (b *bbrSender) hiddenSampleUT(now monotime.Time, sample Bandwidth) Bandwidth {
	l := &b.h.hidden
	if l.told == nil || !b.isAtFullBandwidth {
		return sample
	}
	if l.kept == 0 || now.Sub(l.asked) >= max(b.minRtt/4, time.Millisecond) {
		l.asked = now
		_, l.kept, _ = l.excess()
	}
	return Bandwidth(float64(sample) * l.kept)
}

// hiddenRoundUT looks at the loss reported when a round ends.
func (b *bbrSender) hiddenRoundUT(now monotime.Time) {
	l := &b.h.hidden
	if l.told == nil {
		return
	}
	rate, kept, ok := l.excess()
	if !ok {
		return
	}
	if !l.known || rate < l.own || !b.isAtFullBandwidth && b.roundsWithoutBandwidthGain == 0 {
		// While the rate still grows there is room: this loss is the path's.
		l.known, l.own = true, rate
	}
	if l.testing > 0 {
		if l.testing--; l.testing > 0 {
			return
		}
		l.over = 0
		gone := max(l.own, 1-(1-l.was.rate)/l.was.kept) // what overflow would leave
		if rate > (l.was.rate+gone)/2 {
			l.own = rate
			b.maxBandwidth.Reset(l.was.estimate, b.roundTripCount)
		} else {
			b.h.increaseBackoff(b.h.p.kneeMaxBackoff)
		}
		return
	}
	if kept == 1 || b.mode != bbrModeProbeBw || b.h.roundAppLimited {
		l.over = 0
		return
	}
	if l.over++; l.over < hiddenLossRounds {
		return
	}
	l.was.estimate, l.was.rate, l.was.kept = b.maxBandwidth.GetBest(), rate, kept
	l.testing = hiddenLossTest
	b.maxBandwidth.Reset(Bandwidth(float64(l.was.estimate)*kept), b.roundTripCount)
	b.cycleCurrentOffset = 1 // drain, then cruise, as brakeUT
	b.lastCycleStart = now
	b.pacingGain = pacingGain[1]
}
