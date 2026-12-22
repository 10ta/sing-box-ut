package hachimi

import (
	"strings"
	"testing"
	"time"

	"github.com/sagernet/quic-go"
)

func TestTraceLine(t *testing.T) {
	last := quic.ConnectionStats{BytesSent: 1000, PacketsSent: 10, PacketsLost: 1, PacketsReceived: 5}
	if _, ok := traceLine(last, quic.ConnectionStats{BytesSent: 1000 + traceMinBytes - 1, PacketsSent: 20}, traceInterval); ok {
		t.Fatal("logged an interval below traceMinBytes")
	}
	now := quic.ConnectionStats{
		BytesSent: 1000 + 1_250_000, PacketsSent: 10 + 1000, PacketsLost: 1 + 50, PacketsReceived: 5 + 300,
		MinRTT: 120 * time.Millisecond, SmoothedRTT: 150 * time.Millisecond, CongestionWindow: 64 << 10,
	}
	line, ok := traceLine(last, now, 5*time.Second)
	if !ok {
		t.Fatal("interval not logged")
	}
	for _, want := range []string{"sent 2.0 Mbit/s", "1000 packets (mean 1250 B)", "lost 50 (5.0%)", "received 300 packets", "rtt min 120ms smoothed 150ms", "cwnd 64 KiB", "lost in all 51"} {
		if !strings.Contains(line, want) {
			t.Errorf("%q missing from %q", want, line)
		}
	}
	// PacketsLost can go down (late packets): no underflow.
	if line, ok := traceLine(now, quic.ConnectionStats{BytesSent: now.BytesSent + traceMinBytes, PacketsSent: now.PacketsSent + 200, PacketsLost: 0}, traceInterval); !ok || !strings.Contains(line, "lost 0 (0.0%)") {
		t.Errorf("decreasing loss counter: %q", line)
	}
}
