package hachimi

import (
	"fmt"
	"os"
	"time"

	"github.com/sagernet/quic-go"
	quicCongestion "github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
)

// Server sender trace for field diagnosis. With HACHIMI_TRACE=1 in the
// server's environment, each connection that sent at least traceMinBytes in
// the last traceInterval logs one line: the QUIC counters for that interval
// (sent rate, packets, loss, mean packet size) and the sender's state. Off by
// default; it reads counters that are kept anyway.
const (
	traceInterval = 5 * time.Second
	traceMinBytes = 256 << 10
)

var traceEnabled = os.Getenv("HACHIMI_TRACE") == "1"

func (s *serverSession[U]) startTrace(sender quicCongestion.CongestionControlEx) {
	if !traceEnabled {
		return
	}
	go func() {
		ticker := time.NewTicker(traceInterval)
		defer ticker.Stop()
		last := s.quicConn.ConnectionStats()
		for {
			select {
			case <-s.quicConn.Context().Done():
				return
			case <-ticker.C:
			}
			stats := s.quicConn.ConnectionStats()
			// Not once before the loop: the client may move to another path,
			// and the FEC counters are kept per source address.
			remote := s.quicConn.RemoteAddr()
			if line, ok := traceLine(last, stats, traceInterval); ok {
				if state, ok := congestion.StateOf(sender); ok {
					line += "; sender " + state.String()
				}
				if s.fecConn != nil {
					if stats, ok := s.fecConn.PeerStats(remote); ok {
						line += "; " + stats.String()
					}
				}
				s.logger.Info("trace: ", remote, ": ", line)
			}
			last = stats
		}
	}()
}

// traceLine describes the interval between two snapshots (and the lost packets
// in all: the number falls when a packet declared lost turns out delivered,
// rebuilt by FEC for one), or reports false
// when the connection sent less than traceMinBytes in it.
func traceLine(last, now quic.ConnectionStats, interval time.Duration) (string, bool) {
	bytes := saturatingSub(now.BytesSent, last.BytesSent)
	if bytes < traceMinBytes {
		return "", false
	}
	packets := saturatingSub(now.PacketsSent, last.PacketsSent)
	lost := saturatingSub(now.PacketsLost, last.PacketsLost)
	lossRate := 0.0
	meanSize := uint64(0)
	if packets > 0 {
		lossRate = 100 * float64(lost) / float64(packets)
		meanSize = bytes / packets
	}
	return fmt.Sprintf("sent %.1f Mbit/s, %d packets (mean %d B), lost %d (%.1f%%); received %d packets; rtt min %v smoothed %v deviation %v; cwnd %d KiB; lost in all %d",
		float64(bytes)*8/interval.Seconds()/1e6, packets, meanSize, lost, lossRate,
		saturatingSub(now.PacketsReceived, last.PacketsReceived),
		now.MinRTT.Round(time.Millisecond), now.SmoothedRTT.Round(time.Millisecond), now.MeanDeviation.Round(time.Millisecond),
		now.CongestionWindow/1024, now.PacketsLost), true
}
