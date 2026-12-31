package congestion

import (
	"math"
	"sync"
	"time"

	"github.com/sagernet/quic-go/congestion"
)

// What a sender knows of its path: one account of what is lost and one of what
// is queued. Every decision reads these.

// lossRunMost is the longest run of packets that counts as loss. When more
// follow each other the line was cut, or QUIC gave up packets that were only
// late: neither says how much gets through at a given rate. (At 25% loss, one
// packet in four billion begins such a run.)
const lossRunMost = 16

// lossRuns finds the runs in the packets reported lost.
type lossRuns struct {
	last congestion.PacketNumber
	run  int
}

// mark calls cut for the packets, given in order, of a run that has become
// longer than lossRunMost.
func (r *lossRuns) mark(lost []congestion.LostPacketInfo, cut func(congestion.PacketNumber)) {
	for start := 0; start < len(lost); {
		end := start + 1
		for end < len(lost) && lost[end].PacketNumber == lost[end-1].PacketNumber+1 {
			end++
		}
		run := end - start
		if r.run > 0 && lost[start].PacketNumber == r.last+1 {
			run += r.run // goes on from the last report
		}
		if run > lossRunMost {
			for _, p := range lost[start:end] {
				cut(p.PacketNumber)
			}
		}
		r.last, r.run = lost[end-1].PacketNumber, run
		start = end
	}
}

// lossAccount counts what became of packets. Losses that come together say
// less than as many apart, so it keeps the sum of the squares of the runs: the
// variance of the number lost, if runs are independent of each other.
type lossAccount struct {
	acked, lost uint64
	squares     uint64
	last        congestion.PacketNumber
	run         uint64
}

func (a *lossAccount) add(pn congestion.PacketNumber, lost bool) {
	if !lost {
		a.acked++
		return
	}
	a.lost++
	if a.run > 0 && pn == a.last+1 {
		a.squares += 2*a.run + 1
		a.run++
	} else {
		a.squares++
		a.run = 1
	}
	a.last = pn
}

func (a *lossAccount) total() uint64 { return a.acked + a.lost }

func (a *lossAccount) rate() float64 {
	if a.total() == 0 {
		return 0
	}
	return float64(a.lost) / float64(a.total())
}

// exceeds tells whether a loses more than b by at least so much, and by more
// than the two standard errors that chance explains.
func (a *lossAccount) exceeds(b *lossAccount, least float64) bool {
	if a.total() == 0 || b.total() == 0 {
		return false
	}
	variance := func(c *lossAccount) float64 {
		n := float64(c.total())
		return float64(c.squares) / (n * n)
	}
	return a.rate()-b.rate() > max(least, 2*math.Sqrt(variance(a)+variance(b)))
}

// Delays is the account of the queue on the way to the peer: when packets
// arrived by the peer's clock, less when they left by ours. The clocks do not
// agree, but the smallest difference of the last delayKeep to 2 delayKeep is
// an empty queue, and what others are above it is queue in this direction
// alone. A round trip also has the queue of the way back in it.
type Delays struct {
	access  sync.Mutex
	round   time.Duration // the smallest since the last call of Round
	rounded bool
	base    [2]time.Duration // the smallest of this period and the last
	based   [2]bool
	period  time.Time
}

const delayKeep = 10 * time.Second // as BBR keeps min_rtt; clocks drift 1 ms in it at most

// Add takes the difference for one packet. Safe from any goroutine.
func (d *Delays) Add(now time.Time, delay time.Duration) {
	d.access.Lock()
	defer d.access.Unlock()
	if d.period.IsZero() {
		d.period = now
	}
	if elapsed := now.Sub(d.period); elapsed >= delayKeep {
		d.base[1], d.based[1] = d.base[0], d.based[0] && elapsed < 2*delayKeep
		d.based[0] = false
		d.period = now
	}
	if !d.based[0] || delay < d.base[0] {
		d.base[0], d.based[0] = delay, true
	}
	if !d.rounded || delay < d.round {
		d.round, d.rounded = delay, true
	}
}

// Round returns the smallest queue of the packets since the last call, and
// whether there were any.
func (d *Delays) Round() (queue time.Duration, ok bool) {
	if d == nil {
		return 0, false
	}
	d.access.Lock()
	defer d.access.Unlock()
	if !d.rounded {
		return 0, false
	}
	base := d.base[0]
	if d.based[1] {
		base = min(base, d.base[1])
	}
	d.rounded = false
	return d.round - base, true
}
