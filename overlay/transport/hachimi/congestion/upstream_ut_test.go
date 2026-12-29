package congestion

import (
	"testing"
	"time"

	"github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/quic-go/monotime"
)

// Fixes sing-quic made to its BBR, which this package is a copy of.

// PROBE_RTT lasts a round that begins once the pipe is empty. The end of a
// round that began before says nothing about the path without a queue.
func TestProbeRTTWaitsForItsOwnRound(t *testing.T) {
	b := newHachimiCC(nil)().(*bbrSender)
	now := monotime.Time(int64(time.Hour))
	b.mode = bbrModeProbeRtt
	b.minRtt = 300 * time.Millisecond // PROBE_RTT needs one to have expired
	b.lastSentPacket, b.currentRoundTripEnd = 50, 40
	b.maybeEnterOrExitProbeRtt(now, false, false)
	if b.exitProbeRttAt.IsZero() {
		t.Fatal("no exit scheduled with an empty pipe")
	}
	if b.updateRoundTripCounter(45) {
		t.Fatal("an ACK of a packet sent before the pipe was empty ended the round")
	}
	if !b.updateRoundTripCounter(51) {
		t.Fatal("an ACK of a packet sent after it did not end the round")
	}
}

// When the bandwidth grows, the tracker inserts the ACK heights it has again,
// each with its round. Without one they are taken for the oldest there are.
func TestAckHeightKeepsItsRound(t *testing.T) {
	m := newMaxAckHeightTracker(10)
	const rate = Bandwidth(8_000_000) // 1000 bytes per ms
	at := monotime.Time(int64(time.Hour))
	update := func(round roundTripCount, after time.Duration, bytes congestion.ByteCount) {
		m.Update(rate, false, round, 100, 1, at.Add(after), bytes)
	}
	update(20, 0, 10_000)
	update(20, time.Millisecond, 10_000)
	if best := m.maxAckHeightFilter.GetBest(); best.extraAcked == 0 || best.round != 20 {
		t.Fatalf("height %d of round %d, want one of round 20", best.extraAcked, best.round)
	}
}

// 1 Gbit/s for a minute is more than an int64 of bits times nanoseconds.
func TestBytesFromBandwidthDoNotOverflow(t *testing.T) {
	if got, want := bytesFromBandwidthAndTimeDelta(1_000_000_000, time.Minute), congestion.ByteCount(7_500_000_000); got != want {
		t.Errorf("%d bytes, want %d", got, want)
	}
}
