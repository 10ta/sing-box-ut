package hachimi

// What the current path is compared with. Its readings come from traffic,
// those of the candidates from single probes, so what the traffic itself does
// to a reading must not count: the queue it makes on the way to the server, a
// packet that was rebuilt, an acknowledgment that came late.

import (
	"slices"
	"time"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
)

const (
	// Readings of the current path that count. With the lower quartile of
	// them, a path that became slower shows after 9 rounds.
	pathCurrentWindow = 12
	// A queue measured longer ago says nothing about a reading.
	pathQueueFor = time.Second
)

// low is the lower quartile of the last pathCurrentWindow samples; 0: none.
func (w *pathSamples) low() time.Duration {
	recent := slices.Concat(w.rtt[w.next:], w.rtt[:w.next]) // oldest first
	recent = recent[max(len(recent)-pathCurrentWindow, 0):]
	recent = slices.DeleteFunc(recent, func(rtt time.Duration) bool { return rtt == 0 })
	if len(recent) == 0 {
		return 0
	}
	slices.Sort(recent)
	return recent[len(recent)/4]
}

// rttMeasured is false until the path in use has been measured. Until then
// quic-go tells its default, on a new connection and again after each move.
// Counted three times (addReading), it takes nine samples to outweigh, which a
// connection that only receives needs a minute for.
func rttMeasured(stats quic.ConnectionStats) bool {
	const byDefault = 100 * time.Millisecond // quic-go: DefaultInitialRTT
	return stats.LatestRTT > 0 && (stats.MeanDeviation > 0 || stats.LatestRTT != byDefault)
}

// ownQueue is the part of a reading that is a queue on the way to the server.
// One that stays is taken for the length of the path after 10 to 20 s
// (congestion.Delays), and then counts.
func (s *pathSelector) ownQueue(now time.Time, rtt time.Duration) time.Duration {
	state, ok := congestion.StateOf(s.using)
	if !ok || !state.QueueKnown || now.Sub(state.At) > pathQueueFor {
		return 0
	}
	return max(min(state.Queue, rtt-state.MinRTT), 0)
}

// currentLoss is what the current path loses, both ways together, as probes
// would. With FEC that is not what QUIC misses: most of it is rebuilt.
func (s *pathSelector) currentLoss() float64 {
	loss := s.missedLoss()
	if s.stats == nil {
		return loss
	}
	up, _ := unpackLoss(s.stats.told.Load())
	down, _ := unpackLoss(s.stats.measured.Load())
	return max(loss, 1-(1-up)*(1-down))
}
