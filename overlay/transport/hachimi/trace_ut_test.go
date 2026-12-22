package hachimi

import (
	"strings"
	"testing"
	"time"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/log"
)

func TestTraceLine(t *testing.T) {
	last := quic.ConnectionStats{BytesSent: 1000, PacketsSent: 10, PacketsLost: 1, PacketsReceived: 5}
	at := time.Unix(100, 0)
	if line := newTrafficTrace(last, at).sample(quic.ConnectionStats{BytesSent: 1000 + traceMinBytes - 1, PacketsSent: 20}, at.Add(traceInterval)); line != "" {
		t.Fatal("logged an interval below traceMinBytes")
	}
	now := quic.ConnectionStats{
		BytesSent: 1000 + 1_250_000, PacketsSent: 10 + 1000, PacketsLost: 1 + 50, PacketsReceived: 5 + 300,
		MinRTT: 120 * time.Millisecond, SmoothedRTT: 150 * time.Millisecond, CongestionWindow: 64 << 10,
	}
	w := newTrafficTrace(last, at)
	line := w.sample(now, at.Add(traceInterval))
	if line == "" {
		t.Fatal("interval not logged")
	}
	for _, want := range []string{"sent 2.0 Mbit/s", "1000 packets (mean 1250 B)", "lost 50 (5.0%)", "received 300 packets", "rtt min 120ms smoothed 150ms", "cwnd 64 KiB", "lost in all 51"} {
		if !strings.Contains(line, want) {
			t.Errorf("%q missing from %q", want, line)
		}
	}
	// PacketsLost can go down (late packets): no underflow.
	if line := w.sample(quic.ConnectionStats{BytesSent: now.BytesSent + traceMinBytes, PacketsSent: now.PacketsSent + 200, PacketsLost: 0}, at.Add(2*traceInterval)); line == "" || !strings.Contains(line, "lost 0 (0.0%)") {
		t.Errorf("decreasing loss counter: %q", line)
	}
}

// hachimi_trace is the only switch: without it a client keeps no watch, and
// everything that logs through one accepts that.
func TestTraceOff(t *testing.T) {
	t.Setenv("HACHIMI_TRACE", "1")
	watch := newConnWatch(log.NewNOPFactory().Logger(), nil, nil, false)
	if watch != nil {
		t.Fatal("connection watched without hachimi_trace")
	}
	watch.setSender(nil)
	watch.tracePath(nil)
	if watch.beginDownloadTrace() != nil {
		t.Fatal("download traced without hachimi_trace")
	}
}

func TestTraceQuietIntervals(t *testing.T) {
	at := time.Unix(100, 0)
	var stats quic.ConnectionStats
	w := newTrafficTrace(stats, at)
	next := func() string {
		at = at.Add(traceInterval)
		return w.sample(stats, at)
	}
	if next() != "" {
		t.Fatal("idle connection logged")
	}
	stats.BytesReceived = traceMinBytes
	if line := next(); !strings.Contains(line, "QUIC tx=0B rx=262144B over 5s") {
		t.Fatal(line)
	}
	for range 2 {
		if line := next(); !strings.Contains(line, "QUIC tx=0B rx=0B") {
			t.Fatal(line)
		}
	}
	stats.BytesSent += traceMinBytes
	if next() == "" {
		t.Fatal("recovery missing")
	}
	for range 3 {
		stats.BytesSent += 100
		if line := next(); !strings.Contains(line, "QUIC tx=100B rx=0B") {
			t.Fatal(line)
		}
	}
	if next() != "" {
		t.Fatal("quiet tail not bounded")
	}
}
