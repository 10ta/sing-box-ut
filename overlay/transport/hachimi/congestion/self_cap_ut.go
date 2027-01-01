package congestion

import (
	"math"
	"sync/atomic"
	"time"

	"github.com/sagernet/quic-go/congestion"
)

// A cap on what a connection sends, found by itself when it crowds its path.
//
// Packets that the FEC layer rebuilds are acknowledged like any other, so BBR
// does not notice what a full path with a short queue drops; the repairs for
// it fill the path further. max_mbps ends that, as repairs count towards it,
// but a mobile path is not always as fast as what was written there.
//
// The peer counts the frames that arrived and were lost. Of some hundred
// frames sent at a known rate that says whether more is lost than the path
// loses by itself. Then the sender takes a cap a little below what arrived.
// Loss that the sender caused goes with that, loss of the path stays; so every
// cut is tried out, and one that did not help is taken back and its loss taken
// for the path's own. While nothing is lost beyond that the cap rises, ever
// faster, until the path is full again. Without such loss there is no cap.

const (
	SelfCapFrames = 256 // frames to judge by

	selfCapMargin = 0.05 // more than the path's own loss, and
	selfCapSigma  = 2.5  // standard errors of it
	selfCapLow    = 0.95 // of what arrived
	selfCapStep   = 0.04 // first step up; twice as much each time, until
	selfCapSteep  = 0.25
	selfCapHold   = 500 * time.Millisecond // between steps
	selfCapIdle   = 5 * time.Second        // without a count: it says nothing any more
	selfCapLeast  = 16 << 10               // bytes per second
	selfCapNear   = 1.25                   // times the cap: as good as kept
	selfCapFirst  = 0.3                    // loss of a path nobody knows, at most
	selfCapBurst  = 3                      // packets: a short queue has no room for more
)

// SelfCap belongs to one path. Count runs in the goroutine that reads from it;
// the sender and the repairs use the limiter.
type SelfCap struct {
	on      atomic.Bool
	limiter atomic.Pointer[RateLimiter]
	counted atomic.Int64  // unix nanoseconds of the last count
	lately  atomic.Uint64 // loss of the last count as float64 bits, while there is a cap

	sure atomic.Uint64 // see Sure

	known bool    // own was measured
	own   float64 // loss of the path
	rate  float64 // the cap, bytes per second; 0: none
	step  float64
	at    time.Time // of the last change

	testing      bool
	before       float64 // loss,
	sent         float64 // rate
	back         float64 // and cap before the cut
	frames, lost int     // since
}

// On reports whether anybody uses the cap.
func (c *SelfCap) On() bool { return c.on.Load() }

// Repair charges one repair packet.
func (c *SelfCap) Repair(bytes uint64) { c.limiter.Load().Repair(bytes) }

// current returns the limiter in force, nil for none.
func (c *SelfCap) current() *RateLimiter {
	limiter := c.limiter.Load()
	if limiter != nil && time.Now().UnixNano()-c.counted.Load() > int64(selfCapIdle) {
		return nil
	}
	return limiter
}

func (c *SelfCap) set(now time.Time, rate float64) {
	c.rate, c.at = rate, now
	limiter := NewRateLimiter(uint64(rate))
	if limiter != nil {
		limiter.burst = max(limiter.rate*uint64(limiterBurstWindow)/uint64(time.Second), selfCapBurst*congestion.MaxPacketBufferSize)
		limiter.tokens = float64(limiter.burst)
	}
	c.limiter.Store(limiter)
}

// Loss returns what the last frames counted lost, if there is a cap. The loss
// that the peer reports is a mean over more of them, also of those from before.
func (c *SelfCap) Loss() (loss float64, ok bool) {
	return math.Float64frombits(c.lately.Load()), c.current() != nil
}

// SelfCapWatch sees every count, for a diagnosis: bytes per second and shares.
var SelfCapWatch atomic.Pointer[func(now time.Time, rate, loss, own, limit float64, testing bool)]

// Sure returns how certain the repairs of a flow under way have to be while
// there is a cap, 0 for as certain as ever.
func (c *SelfCap) Sure() float64 {
	if c.current() == nil {
		return 0
	}
	return math.Float64frombits(c.sure.Load())
}

// Count takes what became of frames sent from a time on, at a rate in bytes
// per second while there was something to send.
func (c *SelfCap) Count(now, from time.Time, rate float64, frames, lost int) {
	if frames <= 0 || rate <= 0 {
		return
	}
	if last := c.counted.Swap(now.UnixNano()); now.UnixNano()-last > int64(selfCapIdle) {
		c.set(now, 0)
		c.testing = false
	}
	if watch := SelfCapWatch.Load(); watch != nil {
		counted := float64(lost) / float64(frames)
		defer func() { (*watch)(now, rate, counted, c.own, c.rate, c.testing) }()
	}
	loss := float64(lost) / float64(frames)
	c.lately.Store(math.Float64bits(loss))
	if c.testing {
		// Repairs go at once, for loss from before too: until they are paid
		// for, more leaves than the cap allows and nothing is tried out.
		if from.Before(c.at) || rate > selfCapNear*c.rate {
			return
		}
		c.frames += frames
		c.lost += lost
		if c.frames < SelfCapFrames {
			return
		}
		c.testing = false
		loss = float64(c.lost) / float64(c.frames)
		gone := max(c.own, 1-(1-c.before)*c.sent/c.rate) // if the sender caused it
		if loss > (c.before+gone)/2 {
			c.own, c.known = loss, true
			c.set(now, c.back)
			return
		}
		if !c.known && loss <= selfCapFirst { // what is left is the path's own, and hid some of its speed
			c.own, c.known = loss, true
			c.set(now, c.rate/(1-loss))
			return
		}
	}
	if !c.known && loss <= selfCapFirst {
		c.own, c.known = loss, true // the first frames hardly fill a path
	}
	switch {
	case loss < c.own:
		c.own += (loss - c.own) / 8
	case c.rate == 0 && c.own > 0:
		c.own += (loss - c.own) / 16
	}
	spread := math.Sqrt(max(loss, 1/float64(frames)) * (1 - min(loss, 0.99)) / float64(frames))
	if loss-c.own > selfCapMargin+selfCapSigma*spread {
		limit := max(selfCapLow*rate*(1-loss)/(1-c.own), selfCapLeast)
		if c.rate == 0 || limit < c.rate {
			c.testing, c.before, c.sent, c.back, c.frames, c.lost = true, loss, rate, c.rate, 0, 0
			c.step = selfCapStep
			c.set(now, limit)
		}
		return
	}
	if c.rate > 0 && now.Sub(c.at) > selfCapHold && !from.Before(c.at) && rate > 0.8*c.rate {
		c.set(now, c.rate*(1+c.step))
		c.step = min(2*c.step, selfCapSteep)
	}
}

// selfCapUT looks up the cap of the path in use, when packets were
// acknowledged or lost.
func (b *bbrSender) selfCapUT() {
	if b.h.pathCap == nil {
		return
	}
	b.h.selfCap = nil
	if c := b.h.pathCap(); c != nil {
		c.on.Store(true)
		c.sure.Store(math.Float64bits(b.h.selfCapSure))
		b.h.selfCap = c.current()
	}
}
