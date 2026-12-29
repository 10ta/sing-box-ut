package congestion

import (
	"testing"
	"time"

	"github.com/sagernet/quic-go/congestion"
)

// PROBE_RTT keeps half a BDP in flight, but never more than the sender had
// before, and a plain BBR sender keeps its four packets.
func TestProbeRTTWindow(t *testing.T) {
	b := newHachimiCC(nil)().(*bbrSender)
	b.mode = bbrModeProbeRtt
	b.minRtt = 300 * time.Millisecond
	b.maxBandwidth.Reset(Bandwidth(mbps(40))*BytesPerSecond, 0)
	b.congestionWindow = 2_000_000
	expect := func(name string, want congestion.ByteCount) {
		t.Helper()
		if got := b.GetCongestionWindow(); got < want-want/100 || got > want+want/100 {
			t.Errorf("%s: window %d, want %d", name, got, want)
		}
	}
	expect("half a BDP", 750_000)
	b.congestionWindow = 500_000
	expect("small window", 500_000)
	b.recoveryState = bbrRecoveryStateGrowth
	b.recoveryWindow = 100_000
	expect("recovery", 100_000)
	b.recoveryWindow = 0
	expect("recovery just entered", b.minCongestionWindow)
	b.recoveryState = bbrRecoveryStateNotInRecovery
	b.h.enabled = false
	expect("plain BBR", b.minCongestionWindow)
}
