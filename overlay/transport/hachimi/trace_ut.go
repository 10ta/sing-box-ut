package hachimi

import (
	"fmt"
	"os"
	"time"

	"github.com/sagernet/quic-go"
	quicCongestion "github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
)

// Continue for three quiet intervals after a busy one. A zero transfer
// during a bulk download is useful evidence, not proof of a network fault.
const (
	traceInterval = 5 * time.Second
	traceMinBytes = 256 << 10
	traceTail     = 3
)

// Resolve once per instance. An explicit false also overrides a process default.
func resolveTrace(enabled *bool) bool {
	if enabled != nil {
		return *enabled
	}
	return os.Getenv("HACHIMI_TRACE") == "1"
}

type trafficTrace struct {
	last quic.ConnectionStats
	at   time.Time
	tail int
}

func newTrafficTrace(stats quic.ConnectionStats, now time.Time) *trafficTrace {
	return &trafficTrace{last: stats, at: now}
}

func (s *serverSession[U]) startTrace(sender quicCongestion.CongestionControlEx) {
	if !s.trace || s.logger == nil {
		return
	}
	window := newTrafficTrace(s.quicConn.ConnectionStats(), time.Now())
	go func() {
		ticker := time.NewTicker(traceInterval)
		defer ticker.Stop()
		var cursor fecTraceCursor
		for {
			select {
			case <-s.quicConn.Context().Done():
				if s.fecConn != nil {
					remote := s.quicConn.RemoteAddr()
					if line := cursor.line(s.fecConn, remote, false); line != "" {
						s.logger.Info("trace: ", remote, ": close; ", line)
					}
				}
				return
			case <-ticker.C:
			}
			stats := s.quicConn.ConnectionStats()
			// A migration changes which peer's FEC counters to sample.
			remote := s.quicConn.RemoteAddr()
			line := window.sample(stats, time.Now())
			if line != "" {
				if state, ok := congestion.StateOf(sender); ok {
					line += "; sender " + state.String()
				}
			}
			if extra := cursor.line(s.fecConn, remote, line != ""); extra != "" {
				if line != "" {
					line += "; "
				}
				line += extra
			}
			if line != "" {
				s.logger.Info("trace: ", remote, ": ", line)
			}
		}
	}()
}

// Counters refer to the entire QUIC connection, not the busiest stream.
func (w *trafficTrace) sample(now quic.ConnectionStats, at time.Time) string {
	last, interval := w.last, at.Sub(w.at)
	if interval <= 0 {
		return ""
	}
	w.last, w.at = now, at
	bytes := saturatingSub(now.BytesSent, last.BytesSent)
	received := saturatingSub(now.BytesReceived, last.BytesReceived)
	if max(bytes, received) >= traceMinBytes {
		w.tail = traceTail
	} else if w.tail > 0 {
		w.tail--
	} else {
		return ""
	}
	packets := saturatingSub(now.PacketsSent, last.PacketsSent)
	lost := saturatingSub(now.PacketsLost, last.PacketsLost)
	lossRate := 0.0
	meanSize := uint64(0)
	if packets > 0 {
		lossRate = 100 * float64(lost) / float64(packets)
		meanSize = bytes / packets
	}
	return fmt.Sprintf("sent %.1f Mbit/s, %d packets (mean %d B), lost %d (%.1f%%); received %d packets; rtt min %v smoothed %v deviation %v; cwnd %d KiB; lost in all %d; QUIC tx=%dB rx=%dB over %v",
		float64(bytes)*8/interval.Seconds()/1e6, packets, meanSize, lost, lossRate,
		saturatingSub(now.PacketsReceived, last.PacketsReceived),
		now.MinRTT.Round(time.Millisecond), now.SmoothedRTT.Round(time.Millisecond), now.MeanDeviation.Round(time.Millisecond),
		now.CongestionWindow/1024, now.PacketsLost, bytes, received, interval.Round(time.Millisecond))
}
