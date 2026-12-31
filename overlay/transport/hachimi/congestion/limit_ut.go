package congestion

import (
	"sync"
	"time"

	"github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/quic-go/monotime"
)

// What a sender waited for, for logs only (Options.Trace). quic-go asks the
// controller before every packet: the last answer says why nothing leaves
// until it asks again.
const (
	LimitData   = iota // allowed to send: no data
	LimitWindow        // the congestion window is full
	LimitPacing        // the pacer holds the packet back
	LimitCap           // the shared rate limiter (max_mbps) does
	LimitFlow          // allowed to send, and data waits: no flow control credit
	limitCount
)

var LimitNames = [limitCount]string{"data", "window", "pacing", "cap", "flow"}

// Limits is the time spent waiting for each.
type Limits [limitCount]time.Duration

func (l Limits) Since(old Limits) Limits {
	for i := range l {
		l[i] -= old[i]
	}
	return l
}

func (l Limits) Plus(other Limits) Limits {
	for i := range l {
		l[i] += other[i]
	}
	return l
}

func (l Limits) Total() (total time.Duration) {
	for _, spent := range l {
		total += spent
	}
	return total
}

// limitClock is written on the connection's goroutine and read by the trace.
type limitClock struct {
	access sync.Mutex
	spent  Limits
	reason int
	since  monotime.Time // zero before the first answer

	writing bool // see SetWriting
}

func (c *limitClock) advanceLocked(now monotime.Time) {
	switch {
	case c.since.IsZero():
		c.since = now
	case now > c.since:
		c.spent[c.reasonLocked()] += now.Sub(c.since)
		c.since = now
	}
}

func (c *limitClock) reasonLocked() int {
	if c.writing && c.reason == LimitData {
		return LimitFlow
	}
	return c.reason
}

// advance keeps the reason. The window has no clock of its own to say when it
// was full: that was after the last packet or acknowledgment, seen here.
func (c *limitClock) advance(now monotime.Time) {
	if c == nil {
		return
	}
	c.access.Lock()
	c.advanceLocked(now)
	c.access.Unlock()
}

func (c *limitClock) set(now monotime.Time, reason int) {
	if c == nil {
		return
	}
	c.access.Lock()
	c.advanceLocked(now)
	c.reason = reason
	c.access.Unlock()
}

func (c *limitClock) windowFull() {
	if c == nil {
		return
	}
	c.access.Lock()
	c.reason = LimitWindow
	c.access.Unlock()
}

func (c *limitClock) read(now monotime.Time) Limits {
	if c == nil {
		return Limits{}
	}
	c.access.Lock()
	defer c.access.Unlock()
	spent := c.spent
	if !c.since.IsZero() && now > c.since {
		spent[c.reasonLocked()] += now.Sub(c.since)
	}
	return spent
}

func (c *limitClock) setWriting(now monotime.Time, writing bool) {
	if c == nil {
		return
	}
	c.access.Lock()
	c.advanceLocked(now)
	c.writing = writing
	c.access.Unlock()
}

// SetWriting tells a sender made by NewSender whether the application waits
// for a Write. quic-go takes data from a waiting Write whenever the sender may
// send and the stream and the connection have credit. Safe from any goroutine.
func SetWriting(cc congestion.CongestionControlEx, writing bool) {
	if b, ok := cc.(*bbrSender); ok {
		b.h.limits.setWriting(monotime.Now(), writing)
	}
}

// LimitsOf returns the totals of a sender made by NewSender with
// Options.Trace, up to now. Safe from any goroutine.
func LimitsOf(cc congestion.CongestionControlEx) Limits {
	b, ok := cc.(*bbrSender)
	if !ok {
		return Limits{}
	}
	return b.h.limits.read(monotime.Now())
}
