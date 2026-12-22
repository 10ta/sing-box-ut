package congestion

import (
	"math"
	"sync/atomic"
	"time"

	"github.com/sagernet/quic-go/monotime"
)

// How max_rate is shared between connections.
//
// The token bucket alone is first come, first served: one connection paces at
// the full rate, the others find the bucket empty, measure a low delivery
// rate and settle there (simulation: 9.1 against 0.56 Mbit/s). So every
// connection also gets an allotment, and its pacer is held to it.
//
// Allotments are weighted max-min, recomputed every shareInterval from what
// each connection actually sent:
//   - a connection asks for 1.25 × its send rate + rate / 32, so one held to
//     its allotment keeps asking for more, and a new or idle one can start;
//   - one that asks less than its fair share gets what it asks: a connection
//     limited by its own path or by the application leaves the rest to the
//     others, so a good path ends up with more than a bad one;
//   - the rest is split by weight, 1 − the connection's loss rate: of the
//     bytes the cap allows on the wire, fewer are wasted where less is lost;
//   - what nobody asks for is spread by demand, so the allotments always add
//     up to the cap and a single connection gets all of it.
//
// Repairs of the FEC layer are not sent at a connection's pace, so the
// allotments divide the cap less the share repairs take of the wire bytes.
//
// A connection that sent nothing for shareIdle drops out until it sends again.

const (
	shareInterval   = 50 * time.Millisecond
	shareIdle       = time.Second
	shareGrowth     = 1.25
	shareFloorDenom = 32
)

// limiterShare is one connection's part of a RateLimiter. Fields other than
// allot and lossBits are guarded by the limiter's lock.
type limiterShare struct {
	sent     uint64        // wire bytes since the last measurement
	rate     float64       // measured send rate, bytes per second
	lastSent monotime.Time // last packet
	active   bool
	allot    atomic.Uint64 // bytes per second the pacer may use; 0 = whole cap
	lossBits atomic.Uint64 // loss rate as float64 bits, set by the sender
}

func (s *limiterShare) setLoss(rate float64) {
	s.lossBits.Store(math.Float64bits(rate))
}

func (s *limiterShare) weight() float64 {
	return 1 - math.Float64frombits(s.lossBits.Load())
}

// chargeLocked records a packet of s and recomputes the allotments when s
// joins or an interval has passed.
func (l *RateLimiter) chargeLocked(s *limiterShare, now monotime.Time, bytes uint64) {
	s.sent += bytes
	s.lastSent = now
	if l.measuredAt.IsZero() {
		l.measuredAt = now
	}
	joined := !s.active
	if joined {
		s.active = true
		l.shares = append(l.shares, s)
	}
	if elapsed := now.Sub(l.measuredAt); elapsed >= shareInterval {
		l.measureLocked(now, elapsed)
		l.allocateLocked()
	} else if joined {
		l.allocateLocked()
	}
}

func (l *RateLimiter) measureLocked(now monotime.Time, elapsed time.Duration) {
	sent := l.repaired
	for _, s := range l.shares {
		sent += s.sent
	}
	if sent > 0 {
		l.repairShare += (float64(l.repaired)/float64(sent) - l.repairShare) / 4
	}
	l.repaired = 0
	kept := l.shares[:0]
	for _, s := range l.shares {
		s.rate = float64(s.sent) / elapsed.Seconds()
		s.sent = 0
		if now.Sub(s.lastSent) > shareIdle {
			s.active = false
			s.allot.Store(0)
			continue
		}
		kept = append(kept, s)
	}
	clear(l.shares[len(kept):])
	l.shares = kept
	l.measuredAt = now
}

func (l *RateLimiter) allocateLocked() {
	n := len(l.shares)
	if n == 0 {
		return
	}
	demands := make([]float64, n)
	weights := make([]float64, n)
	floor := float64(l.rate) / shareFloorDenom
	for i, s := range l.shares {
		demands[i] = shareGrowth*s.rate + floor
		weights[i] = s.weight()
	}
	for i, a := range allocate(float64(l.rate)*(1-l.repairShare), demands, weights) {
		l.shares[i].allot.Store(uint64(a))
	}
}

// allocate splits capacity by weighted max-min fairness and spreads what is
// left over by demand, so the result always adds up to capacity.
func allocate(capacity float64, demands, weights []float64) []float64 {
	n := len(demands)
	result := make([]float64, n)
	open := make([]bool, n)
	for i := range open {
		open[i] = true
	}
	remaining := capacity
	for {
		var weightSum float64
		for i := range n {
			if open[i] {
				weightSum += weights[i]
			}
		}
		if weightSum == 0 {
			break
		}
		unit := remaining / weightSum
		settled := false
		for i := range n {
			if open[i] && demands[i] <= weights[i]*unit {
				result[i] = demands[i]
				remaining -= demands[i]
				open[i] = false
				settled = true
			}
		}
		if !settled {
			for i := range n {
				if open[i] {
					result[i] = weights[i] * unit
				}
			}
			return result
		}
	}
	// Everyone got what they asked: spread the rest by demand.
	var demandSum float64
	for _, d := range demands {
		demandSum += d
	}
	if demandSum > 0 && remaining > 0 {
		for i := range n {
			result[i] += remaining * demands[i] / demandSum
		}
	}
	return result
}
