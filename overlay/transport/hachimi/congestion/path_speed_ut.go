package congestion

import (
	"sync"
	"time"
)

// A new connection starts from what the last one to the same place reached.
//
// Startup takes most of the first megabyte of a new connection: it grows from
// 32 packets, whatever the path carried a minute ago. As in Careful Resume
// (draft-ietf-tsvwg-careful-resume), the sender begins with half of the
// remembered rate, if the round trip is about what it was, and goes on with
// startup from there. Where the path has become slower, the usual signs of
// too much, loss and queue, slow it down.
//
// The loss is remembered too. Much leaves before the peer's first report, and
// without a figure the FEC layer would take the path for a lossy one.

const (
	pathSpeedKeep = 10 * time.Minute
	pathSpeedMost = 1024 // places
)

// PathSpeed is what was measured to one place.
type PathSpeed struct {
	access sync.Mutex
	rate   Bandwidth // of data
	rtt    time.Duration
	loss   uint32 // as Options.PathLoss returned it
	at     time.Time
}

func (p *PathSpeed) store(now time.Time, rate Bandwidth, rtt time.Duration, loss uint32) {
	p.access.Lock()
	p.rate, p.rtt, p.loss, p.at = rate, rtt, loss, now
	p.access.Unlock()
}

// recall returns the rate if it is recent and was measured at such a round trip.
func (p *PathSpeed) recall(now time.Time, rtt time.Duration) (rate Bandwidth, ok bool) {
	p.access.Lock()
	defer p.access.Unlock()
	if p.at.IsZero() || now.Sub(p.at) > pathSpeedKeep || rtt > 2*p.rtt || rtt < p.rtt/2 {
		return 0, false
	}
	return p.rate, true
}

// Loss returns the last loss if it is recent, 0 for none.
func (p *PathSpeed) Loss() uint32 {
	if p.expired(time.Now()) {
		return 0
	}
	p.access.Lock()
	defer p.access.Unlock()
	return p.loss
}

func (p *PathSpeed) expired(now time.Time) bool {
	p.access.Lock()
	defer p.access.Unlock()
	return now.Sub(p.at) > pathSpeedKeep
}

// PathSpeeds holds the speeds by place: a user at an address. The zero value
// is ready.
type PathSpeeds struct {
	access sync.Mutex
	places map[any]*PathSpeed
}

// Of returns the entry of a place, a new one if there is none.
func (p *PathSpeeds) Of(place any) *PathSpeed {
	now := time.Now()
	p.access.Lock()
	defer p.access.Unlock()
	if speed := p.places[place]; speed != nil {
		return speed
	}
	if p.places == nil {
		p.places = make(map[any]*PathSpeed)
	}
	if len(p.places) >= pathSpeedMost {
		for key, speed := range p.places {
			if speed.expired(now) {
				delete(p.places, key)
			}
		}
		for key := range p.places { // all in use: any one
			if len(p.places) < pathSpeedMost {
				break
			}
			delete(p.places, key)
		}
	}
	speed := new(PathSpeed)
	p.places[place] = speed
	return speed
}

// resumeUT runs when the sender learns the round trip of its connection, after
// the handshake and before it sends data.
func (b *bbrSender) resumeUT() {
	if b.h.speed == nil || b.rttStats == nil {
		return
	}
	rtt := b.rttStats.MinRTT()
	if rtt <= 0 {
		return
	}
	rate, ok := b.h.speed.recall(time.Now(), rtt)
	if !ok {
		return
	}
	rate /= 2
	window := bdpFromRttAndBandwidth(rtt, rate)
	if window <= b.congestionWindow {
		return
	}
	b.congestionWindow = min(window, b.maxCongestionWindow)
	b.pacingRate = max(rate, b.PacingRate())
}

// rememberUT keeps the speed when a round with enough data ends.
func (b *bbrSender) rememberUT() {
	if b.h.speed == nil || !b.isAtFullBandwidth || b.h.roundAppLimited || b.minRtt == 0 {
		return
	}
	if rate := b.bandwidthEstimate(); rate > 0 {
		var loss uint32
		if b.h.pathLoss != nil {
			loss = b.h.pathLoss()
		}
		b.h.speed.store(time.Now(), rate, b.minRtt, loss)
	}
}
