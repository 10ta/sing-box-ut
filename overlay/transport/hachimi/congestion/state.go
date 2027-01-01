package congestion

import (
	"fmt"
	"time"

	"github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/quic-go/monotime"
)

// State is a snapshot of a sender for logs. The sender publishes it on its
// connection's goroutine at most every statePublishEvery, when it sends a
// packet or handles an ACK or loss; a sender that neither sends nor hears
// anything keeps its last snapshot, which is itself the sign of a stall.
type State struct {
	At           time.Time
	Mode         string
	Bandwidth    Bandwidth // estimate, after the knee ceiling
	PacingRate   Bandwidth
	MinRTT       time.Duration
	Window       congestion.ByteCount
	InFlight     congestion.ByteCount
	Ceiling      Bandwidth
	SelfCap      Bandwidth // see self_cap_ut.go; 0: none
	Backoff      int
	Loss         float64       // of the path, that pacing makes up for
	Queue        time.Duration // on the way to the peer, the least of the last round
	QueueKnown   bool          // the peer reports arrivals
	SentPackets  uint64
	AckedPackets uint64
	LostPackets  uint64
}

const statePublishEvery = 100 * time.Millisecond

var modeNames = [...]string{bbrModeStartup: "startup", bbrModeDrain: "drain", bbrModeProbeBw: "probe_bw", bbrModeProbeRtt: "probe_rtt"}

func (s State) String() string {
	mbps := func(b Bandwidth) float64 { return float64(b) / 1e6 }
	return fmt.Sprintf("%s bw %.1f pacing %.1f ceiling %.1f Mbit/s, min_rtt %v, cwnd %d KiB, in flight %d KiB, backoff %d, packets sent %d acked %d lost %d, %v ago",
		s.Mode, mbps(s.Bandwidth), mbps(s.PacingRate), mbps(s.Ceiling), s.MinRTT.Round(time.Millisecond),
		s.Window/1024, s.InFlight/1024, s.Backoff, s.SentPackets, s.AckedPackets, s.LostPackets,
		time.Since(s.At).Round(time.Millisecond))
}

// StateOf returns the last snapshot of a sender made by NewSender, if any.
// Safe from any goroutine.
func StateOf(cc congestion.CongestionControlEx) (State, bool) {
	b, ok := cc.(*bbrSender)
	if !ok {
		return State{}, false
	}
	state := b.h.state.Load()
	if state == nil {
		return State{}, false
	}
	return *state, true
}

func (b *bbrSender) publishStateUT(now monotime.Time) {
	if !b.h.statePublished.IsZero() && now.Sub(b.h.statePublished) < statePublishEvery {
		return
	}
	b.h.statePublished = now
	mode := "unknown"
	if int(b.mode) >= 0 && int(b.mode) < len(modeNames) {
		mode = modeNames[b.mode]
	}
	selfCap := Bandwidth(0)
	if b.h.selfCap != nil {
		selfCap = Bandwidth(b.h.selfCap.rate) * BytesPerSecond
	}
	b.h.state.Store(&State{
		At:           now.ToTime(),
		Mode:         mode,
		Bandwidth:    b.bandwidthEstimate(),
		PacingRate:   b.PacingRate(),
		MinRTT:       b.minRtt,
		Window:       b.GetCongestionWindow(),
		InFlight:     b.bytesInFlight,
		Ceiling:      b.h.ceiling,
		SelfCap:      selfCap,
		Backoff:      b.h.backoff,
		Loss:         b.h.lossRate,
		Queue:        b.h.lastQueue,
		QueueKnown:   b.h.queueKnown,
		SentPackets:  b.h.sentPackets,
		AckedPackets: b.h.ackedPackets,
		LostPackets:  b.h.lostPackets,
	})
}
