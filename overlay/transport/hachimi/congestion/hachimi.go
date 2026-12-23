package congestion

// hachimi: the changes to sing-quic's BBR (congestion_meta2) live here; the
// copied files only call into them at lines marked "// hachimi:".
//
//  1. ProbeBW keeps at most 1.5 BDP in flight (BBR: 2), and the ACK
//     aggregation allowance on top is capped at 0.25 BDP.
//  2. Delay brake: when the smallest RTT sample of two cruise rounds in a row
//     sits above min_rtt + clamp(min_rtt / 10, 10 ms, queue_target = 30 ms)
//     and the second delivered less than the bandwidth estimate, the estimate
//     is too high (ACK aggregation, bursts behind a policer): it is lowered
//     to the rate the round delivered, by at most 15 % at a time, the queue
//     is drained, and probing backs off. RTT also varies without a queue of
//     ours, so one brake must stay cheap.
//     The path itself can also become longer and stay so. An RTT within
//     queue_target of min_rtt is therefore checked first: one round is paced
//     at 0.75, and only if the RTT falls with it is the queue ours and the
//     estimate lowered. Otherwise the brake counts from the longer RTT until
//     min_rtt expires, still never above min_rtt + queue_target.
//  3. Loss compensation: pacing = gain × bw / (1 − p), with p the loss rate
//     of packets sent in the drain phase (0.75 × bw, below capacity, so their
//     loss is the path's, not ours). p is capped at 0.25: then even the drain
//     phase stays at or below the estimate, which keeps p honest.
//  4. Knee detection: per gain cycle, the loss rate of probe packets (1.25 ×)
//     is compared with cruise packets. Extra loss above max(5 %, 2 SE) means
//     a policer or a shallow buffer sits at the cruise rate: the estimate is
//     capped there and probing backs off (1 … 64 cycles); a probe that shows
//     no extra loss lifts the cap.
//  5. max_rate: one token bucket shared by all connections of an inbound or
//     outbound, counted in bytes on the wire (IPv4/UDP baseline plus DatagramOverhead);
//     each connection's pacer is held to its allotment of it (share.go).
//  6. Unfilled pipe: a packet sent with less than half a BDP in flight, by a
//     sender that its window has not held back for a min_rtt, counts as
//     application-limited.
//     Its sample shows how little was sent, not what the path carries. quic-go
//     reports only pauses, so it misses retransmissions after a short
//     response; one such sample replaced the whole estimate once the filter's
//     older ones had expired.
//
// Options.QueueTarget is the user's trade-off (queue against throughput);
// Options.Tuning overrides the other constants for field experiments.

import (
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/quic-go/monotime"
)

// Options configures the controller of one connection.
type Options struct {
	// StreamStartup selects the bounded new-stream queue in the transport.
	StreamStartup bool
	// Limiter is shared by every connection of one inbound or outbound; nil
	// means no rate cap.
	Limiter *RateLimiter
	// DatagramOverhead counts framing and IP headers beyond the IPv4/UDP baseline.
	DatagramOverhead uint64
	// QueueTarget is the most queue the delay brake tolerates; 0 = 30 ms.
	QueueTarget time.Duration
	Tuning      Tuning
}

// Tuning overrides the controller's constants, for experiments; a zero field
// keeps the default. The protocol package checks the ranges.
type Tuning struct {
	BrakeQueueShare         float64       // tolerated queue as a share of min_rtt (0.1)
	BrakeQueueMin           time.Duration // tolerated queue at least (10 ms, at most QueueTarget)
	BrakeMaxBackoff         int           // probe backoff after a brake, cycles (4)
	CwndGain                float64       // ProbeBW cwnd gain (1.5)
	AckHeightMaxBDP         float64       // ACK aggregation allowance, BDP (0.25)
	LossMaxRate             float64       // cap of the compensated loss rate (0.25)
	KneeMinExtraLoss        float64       // probe loss over cruise loss that marks a knee (0.05)
	KneeMaxBackoff          int           // probe backoff after a knee, cycles (64)
	DisableBrake            bool
	DisableLossCompensation bool
	DisableKnee             bool
}

// params are the resolved settings of one connection.
type params struct {
	queueTarget      time.Duration
	brakeQueueShare  float64
	brakeQueueMin    time.Duration
	brakeMaxBackoff  int
	ackHeightMaxBDP  float64
	lossMaxRate      float64
	kneeMinExtraLoss float64
	kneeMaxBackoff   int
	brake            bool
	brakeCheck       bool // tell a longer path from a queue first; tests turn it off
	lossCompensation bool
	knee             bool
}

func pick[T int | float64 | time.Duration](value, fallback T) T {
	if value > 0 {
		return value
	}
	return fallback
}

func (o Options) params() params {
	t := o.Tuning
	p := params{
		queueTarget:      pick(o.QueueTarget, defaultQueueTarget),
		brakeQueueShare:  pick(t.BrakeQueueShare, defaultBrakeQueueShare),
		brakeQueueMin:    pick(t.BrakeQueueMin, defaultBrakeQueueMin),
		brakeMaxBackoff:  pick(t.BrakeMaxBackoff, defaultBrakeMaxBackoff),
		ackHeightMaxBDP:  pick(t.AckHeightMaxBDP, defaultAckHeightMaxBDP),
		lossMaxRate:      pick(t.LossMaxRate, defaultLossMaxRate),
		kneeMinExtraLoss: pick(t.KneeMinExtraLoss, defaultKneeMinExtraLoss),
		kneeMaxBackoff:   pick(t.KneeMaxBackoff, defaultKneeMaxBackoff),
		brake:            !t.DisableBrake,
		brakeCheck:       true,
		lossCompensation: !t.DisableLossCompensation,
		knee:             !t.DisableKnee,
	}
	p.brakeQueueMin = min(p.brakeQueueMin, p.queueTarget)
	return p
}

// brakeThreshold is the smallest RTT of a cruise round above which the
// brake acts.
func (p params) brakeThreshold(minRtt time.Duration) time.Duration {
	queue := time.Duration(float64(minRtt) * p.brakeQueueShare)
	return minRtt + min(max(queue, p.brakeQueueMin), p.queueTarget)
}

// ProfileHachimi is the conservative profile with a lower ProbeBW cwnd gain.
var ProfileHachimi = Profile{
	name:                                "hachimi",
	highGain:                            2.25,
	highCwndGain:                        1.75,
	congestionWindowGainConstant:        1.5,
	numStartupRtts:                      2,
	drainToTarget:                       true,
	detectOvershooting:                  true,
	bytesLostMultiplier:                 1,
	enableOverestimateAvoidance:         true,
	reduceExtraAckedOnBandwidthIncrease: true,
	valid:                               true,
}

// NewSender returns the hachimi controller for one QUIC connection.
func NewSender(initialMaxDatagramSize congestion.ByteCount, options Options) congestion.CongestionControlEx {
	profile := ProfileHachimi
	if options.Tuning.CwndGain > 0 {
		profile.congestionWindowGainConstant = options.Tuning.CwndGain
	}
	b := NewBbrSenderWithProfile(initialMaxDatagramSize, profile)
	b.h.enabled = true
	b.h.limiter = options.Limiter
	if options.Limiter != nil {
		b.h.share = &limiterShare{}
		b.h.datagramOverhead = options.DatagramOverhead
	}
	b.h.p = options.params()
	return b
}

const (
	// The queue the brake tolerates: a tenth of min_rtt, at least 10 ms (ACK
	// timing noise on short paths), at most queue_target (a share of min_rtt
	// alone let a 240 ms path queue 70 ms).
	defaultQueueTarget      = 30 * time.Millisecond
	defaultBrakeQueueShare  = 0.1
	defaultBrakeQueueMin    = 10 * time.Millisecond
	defaultBrakeMaxBackoff  = 4
	brakeRounds             = 2    // rounds in a row above the threshold
	brakeMinShare           = 0.85 // of the estimate, left by one brake
	brakeCheckRounds        = 2    // the draining round, and the one its RTT samples arrive in
	brakeCheckMinFall       = 0.05 // of the RTT: less than this cannot be told from noise
	defaultKneeMaxBackoff   = 64
	defaultKneeMinExtraLoss = 0.05
	defaultLossMaxRate      = 0.25
	defaultAckHeightMaxBDP  = 0.25
	kneeMinProbe            = 20
	kneeMinCruise           = 50
	lossMinPackets          = 50
	wireOverhead            = 28 // IPv4 + UDP headers
	phaseRingSize           = 1 << 14
	limiterBurstWindow      = 5 * time.Millisecond
	limiterMinBurst         = 10 // packets
	limiterMaxOwed          = 100 * time.Millisecond
)

type sendPhase uint8

const (
	phaseNone sendPhase = iota
	phaseProbe
	phaseCruise
	phaseDrain
	phaseCount
)

type phaseCounter struct {
	acked uint64
	lost  uint64
}

func (c phaseCounter) total() uint64 {
	return c.acked + c.lost
}

func (c phaseCounter) lossRate() float64 {
	if c.total() == 0 {
		return 0
	}
	return float64(c.lost) / float64(c.total())
}

type hachimiState struct {
	// Off in a plain BbrSender (the baseline of the simulation test): every
	// hook then leaves BBR's behaviour unchanged.
	enabled bool

	// Snapshot for logs, see state.go.
	state          atomic.Pointer[State]
	statePublished monotime.Time
	sentPackets    uint64
	ackedPackets   uint64
	lostPackets    uint64

	limiter          *RateLimiter
	datagramOverhead uint64
	share            *limiterShare // this connection's part of limiter
	p                params

	// Phase each sent packet was paced in, by packet number; 0 = unknown.
	phases [phaseRingSize]sendPhase

	// Per-phase outcome counters for knee detection and loss estimation.
	knee [phaseCount]phaseCounter
	loss phaseCounter

	// Loss rate of the path (EWMA), from drain-phase packets.
	lossRate float64

	// Cap on the bandwidth estimate set by knee detection; 0 = none.
	ceiling Bandwidth

	// Probe backoff: the next skipLeft probes are paced at 1.0.
	backoff  int
	skipLeft int
	// The current cycle's probe was skipped.
	probeSkipped bool

	// Round accounting for the delay brake.
	roundMinRtt     time.Duration
	roundMinGain    float64
	roundMaxGain    float64
	prevRoundCruise bool
	roundStart      monotime.Time
	roundStartAcked congestion.ByteCount
	roundAppLimited bool
	queuedRounds    int // eligible rounds in a row above the threshold

	// A check of whether the queue is ours (checkRounds > 0): the smallest
	// RTT and the delivery rate of the round that started it, and the fall of
	// the RTT to expect if it is.
	checkRounds int
	checkRtt    time.Duration
	checkRate   Bandwidth
	checkFall   time.Duration
	// The path's RTT as the last check found it, held for minRttExpiry.
	pathRtt      time.Duration
	pathRttUntil monotime.Time
	brakes       uint64
	longerPaths  uint64

	// The sender filled the pipe and has not stayed far below its window for
	// a min_rtt since (lowSince: when it fell there), see pipeUnfilledUT.
	pipeFilled bool
	lowSince   monotime.Time
}

func (h *hachimiState) phaseSlot(pn congestion.PacketNumber) *sendPhase {
	return &h.phases[uint64(pn)%phaseRingSize]
}

func (h *hachimiState) increaseBackoff(limit int) {
	if h.backoff < limit {
		h.backoff = max(1, h.backoff*2)
		if h.backoff > limit {
			h.backoff = limit
		}
	}
	h.skipLeft = h.backoff
}

func (b *bbrSender) currentPhaseUT() sendPhase {
	if b.mode != bbrModeProbeBw {
		return phaseNone
	}
	switch {
	case b.pacingGain > 1:
		return phaseProbe
	case b.pacingGain < 1:
		return phaseDrain
	default:
		return phaseCruise
	}
}

func (b *bbrSender) wireSizeUT(bytes congestion.ByteCount) uint64 {
	return uint64(bytes) + b.h.datagramOverhead + wireOverhead
}

// pipeUnfilledUT reports whether a packet leaves with too little in flight for
// its bandwidth sample to say anything about the path. In recovery the window
// can hold a busy sender below half a BDP: those samples still count, or the
// estimate could not follow a path that became slower. When recovery ends the
// window jumps back, hence the min_rtt a busy sender gets to refill the pipe.
func (b *bbrSender) pipeUnfilledUT(now monotime.Time, bytesInFlight congestion.ByteCount) bool {
	if !b.h.enabled || !b.isAtFullBandwidth {
		return false
	}
	switch {
	case bytesInFlight >= b.getTargetCongestionWindow(1)/2:
		b.h.pipeFilled = true
		b.h.lowSince = 0
	case bytesInFlight >= b.GetCongestionWindow()/2:
		b.h.lowSince = 0
	case b.h.lowSince.IsZero():
		b.h.lowSince = now
	case now.Sub(b.h.lowSince) > b.getMinRtt():
		b.h.pipeFilled = false
	}
	return !b.h.pipeFilled
}

// onPacketSentUT tags the packet with its pacing phase and charges the
// shared rate limiter.
func (b *bbrSender) onPacketSentUT(sentTime monotime.Time, packetNumber congestion.PacketNumber, bytes congestion.ByteCount) {
	b.h.sentPackets++
	defer b.publishStateUT(sentTime)
	*b.h.phaseSlot(packetNumber) = b.currentPhaseUT()
	if b.h.limiter != nil {
		b.h.limiter.consume(b.h.share, sentTime, b.wireSizeUT(bytes))
	}
}

func (b *bbrSender) hasLimiterBudgetUT(now monotime.Time) bool {
	return b.h.limiter == nil || b.h.limiter.available(now, b.wireSizeUT(b.maxDatagramSize))
}

func (b *bbrSender) timeUntilSendUT(pacerTime monotime.Time) monotime.Time {
	if b.h.limiter == nil {
		return pacerTime
	}
	limiterTime := b.h.limiter.timeUntil(b.wireSizeUT(b.maxDatagramSize))
	if limiterTime.After(pacerTime) {
		return limiterTime
	}
	return pacerTime
}

// clampPacerUT keeps one connection's pacing rate within its share of
// max_rate (share.go).
func (b *bbrSender) clampPacerUT(bytesPerSecond congestion.ByteCount) congestion.ByteCount {
	if b.h.limiter == nil {
		return bytesPerSecond
	}
	limit := congestion.ByteCount(b.h.limiter.rate)
	if allot := congestion.ByteCount(b.h.share.allot.Load()); allot > 0 && allot < limit {
		limit = allot
	}
	if bytesPerSecond > limit {
		return max(limit, minBps)
	}
	return bytesPerSecond
}

// capBandwidthUT applies the knee ceiling to the bandwidth estimate.
func (b *bbrSender) capBandwidthUT(bw Bandwidth) Bandwidth {
	if b.h.ceiling != 0 && bw > b.h.ceiling {
		return b.h.ceiling
	}
	return bw
}

// lossFactorUT is 1 / (1 − p).
func (b *bbrSender) lossFactorUT() float64 {
	if b.h.lossRate == 0 {
		return 1
	}
	return 1 / (1 - b.h.lossRate)
}

func (b *bbrSender) compensateUT(rate Bandwidth) Bandwidth {
	if b.h.lossRate == 0 {
		return rate
	}
	return Bandwidth(float64(rate) * b.lossFactorUT())
}

// ackHeightUT caps BBR's ACK aggregation allowance at 0.25 BDP.
func (b *bbrSender) ackHeightUT() congestion.ByteCount {
	height := b.sampler.MaxAckHeight()
	if !b.h.enabled {
		return height
	}
	bdp := bdpFromRttAndBandwidth(b.getMinRtt(), b.bandwidthEstimate())
	limit := congestion.ByteCount(b.h.p.ackHeightMaxBDP * float64(bdp))
	if bdp > 0 && height > limit {
		return limit
	}
	return height
}

// onCongestionEventUT runs after the sampler and the round counter were
// updated, before the gain cycle, pacing rate and window are.
func (b *bbrSender) onCongestionEventUT(eventTime monotime.Time, isRoundStart bool, sampleRtt time.Duration, appLimited bool, ackedPackets []congestion.AckedPacketInfo, lostPackets []congestion.LostPacketInfo) {
	b.h.ackedPackets += uint64(len(ackedPackets))
	b.h.lostPackets += uint64(len(lostPackets))
	defer b.publishStateUT(eventTime)
	if !b.h.enabled {
		return
	}
	b.noteGainUT()
	for _, p := range ackedPackets {
		b.countOutcomeUT(p.PacketNumber, false)
	}
	for _, p := range lostPackets {
		b.countOutcomeUT(p.PacketNumber, true)
	}
	if isRoundStart {
		b.endRoundUT(eventTime)
	}
	if sampleRtt != infRTT && sampleRtt > 0 && (b.h.roundMinRtt == 0 || sampleRtt < b.h.roundMinRtt) {
		b.h.roundMinRtt = sampleRtt
	}
	b.h.roundAppLimited = b.h.roundAppLimited || appLimited
}

func (b *bbrSender) countOutcomeUT(pn congestion.PacketNumber, lost bool) {
	slot := b.h.phaseSlot(pn)
	phase := *slot
	*slot = phaseNone
	if phase == phaseNone {
		return
	}
	counter := &b.h.knee[phase]
	if lost {
		counter.lost++
	} else {
		counter.acked++
	}
	if phase == phaseDrain && b.h.p.lossCompensation {
		if lost {
			b.h.loss.lost++
		} else {
			b.h.loss.acked++
		}
		if b.h.loss.total() >= lossMinPackets {
			b.h.lossRate += (b.h.loss.lossRate() - b.h.lossRate) / 4
			b.h.lossRate = min(b.h.lossRate, b.h.p.lossMaxRate)
			if b.h.lossRate < 0.001 {
				b.h.lossRate = 0
			}
			if b.h.share != nil {
				b.h.share.setLoss(b.h.lossRate)
			}
			b.h.loss = phaseCounter{}
		}
	}
}

// noteGainUT records the pacing gains used in the current round.
func (b *bbrSender) noteGainUT() {
	b.h.roundMinGain = min(b.h.roundMinGain, b.pacingGain)
	b.h.roundMaxGain = max(b.h.roundMaxGain, b.pacingGain)
}

// endRoundUT closes the round that just ended: the delay brake looks at it.
func (b *bbrSender) endRoundUT(now monotime.Time) {
	h := &b.h
	delivered := b.sampler.TotalBytesAcked() - h.roundStartAcked
	elapsed := now.Sub(h.roundStart)
	// The RTT samples of a round belong to packets sent in the round before,
	// so both must have been free of probing, and of draining, which delivers
	// less than the estimate by design.
	cruise := b.mode == bbrModeProbeBw && h.roundMinGain == 1 && h.roundMaxGain == 1
	eligible := h.p.brake && cruise && h.prevRoundCruise && !h.roundStart.IsZero() && !h.roundAppLimited &&
		b.minRtt > 0 && delivered >= 4*b.maxDatagramSize && elapsed > 0
	h.prevRoundCruise = cruise
	switch {
	case h.checkRounds > 0:
		b.advanceCheckUT(now)
	case eligible && h.roundMinRtt > b.brakeLimitUT(now):
		h.queuedRounds++
		if rate := BandwidthFromDelta(delivered, elapsed); h.queuedRounds >= brakeRounds && rate < b.bandwidthEstimate() {
			if !b.startCheckUT(now, rate) {
				b.brakeUT(now, rate)
			}
		}
	default:
		h.queuedRounds = 0
	}
	h.roundMinGain = b.pacingGain
	h.roundMaxGain = b.pacingGain
	h.roundMinRtt = 0
	h.roundStart = now
	h.roundStartAcked = b.sampler.TotalBytesAcked()
	h.roundAppLimited = false
}

// brakeLimitUT is the RTT above which the brake acts now: from min_rtt, or
// from the longer RTT a check found, but at most queue_target over min_rtt.
func (b *bbrSender) brakeLimitUT(now monotime.Time) time.Duration {
	limit := b.h.p.brakeThreshold(b.minRtt)
	if b.h.pathRtt > b.minRtt && now.Before(b.h.pathRttUntil) {
		limit = max(limit, min(b.h.p.brakeThreshold(b.h.pathRtt), b.minRtt+b.h.p.queueTarget))
	}
	return limit
}

// startCheckUT drains one round without touching the estimate, to see whether
// the RTT falls. It refuses when the answer would not matter (the RTT is past
// queue_target) or would not show: a queue of ours shrinks in a round at
// 0.75 × estimate by the share of what is delivered that then stays unsent.
func (b *bbrSender) startCheckUT(now monotime.Time, delivered Bandwidth) bool {
	h := &b.h
	if !h.p.brakeCheck || delivered == 0 || h.roundMinRtt > b.minRtt+h.p.queueTarget {
		return false
	}
	share := 1 - pacingGain[1]*float64(b.bandwidthEstimate())/float64(delivered)
	if share < brakeCheckMinFall {
		return false
	}
	h.checkRounds = brakeCheckRounds
	h.checkRtt = h.roundMinRtt
	h.checkRate = delivered
	h.checkFall = min(h.roundMinRtt-b.minRtt, time.Duration(share*float64(h.roundMinRtt)))
	h.queuedRounds = 0
	b.drainUT(now)
	return true
}

func (b *bbrSender) advanceCheckUT(now monotime.Time) {
	h := &b.h
	h.checkRounds--
	if b.mode != bbrModeProbeBw || h.roundMinRtt == 0 {
		h.checkRounds = 0 // PROBE_RTT measures the path itself
		return
	}
	if h.checkRounds > 0 {
		return
	}
	if h.checkRtt-h.roundMinRtt < h.checkFall/2 {
		h.longerPaths++
		h.pathRtt = h.roundMinRtt
		h.pathRttUntil = now.Add(minRttExpiry)
		return
	}
	h.pathRtt = 0
	b.lowerEstimateUT(h.checkRate)
	if h.roundMinRtt > b.brakeLimitUT(now) {
		b.drainUT(now)
	}
}

// brakeUT lowers the estimate and drains the queue.
func (b *bbrSender) brakeUT(now monotime.Time, delivered Bandwidth) {
	b.lowerEstimateUT(delivered)
	b.drainUT(now)
}

// lowerEstimateUT lowers the estimate to what a round delivered, below it.
func (b *bbrSender) lowerEstimateUT(delivered Bandwidth) {
	estimate := b.bandwidthEstimate()
	least := Bandwidth(brakeMinShare * float64(estimate))
	b.maxBandwidth.Reset(min(max(delivered, least), estimate), b.roundTripCount)
	b.h.brakes++
	b.h.queuedRounds = 0
	b.h.increaseBackoff(b.h.p.brakeMaxBackoff)
}

// drainUT starts the 0.75 phase, which cruise follows.
func (b *bbrSender) drainUT(now monotime.Time) {
	b.cycleCurrentOffset = 1
	b.lastCycleStart = now
	b.pacingGain = pacingGain[1]
}

// onGainCycleAdvanceUT runs after PROBE_BW moved to the next phase.
func (b *bbrSender) onGainCycleAdvanceUT() {
	if !b.h.enabled {
		return
	}
	if b.cycleCurrentOffset == 0 {
		// A new cycle: judge the last probe, then decide whether to probe now.
		b.evaluateKneeUT()
		b.h.probeSkipped = false
		if b.h.skipLeft > 0 {
			b.h.skipLeft--
			b.h.probeSkipped = true
			b.pacingGain = 1
		}
	}
	b.noteGainUT()
}

func (b *bbrSender) evaluateKneeUT() {
	h := &b.h
	probe, cruise := h.knee[phaseProbe], h.knee[phaseCruise]
	if probe.total() < kneeMinProbe || cruise.total() < kneeMinCruise {
		return
	}
	h.knee[phaseProbe] = phaseCounter{}
	h.knee[phaseCruise] = phaseCounter{}
	h.knee[phaseDrain] = phaseCounter{}
	if !h.p.knee {
		return
	}
	lp, lc := probe.lossRate(), cruise.lossRate()
	se := math.Sqrt(lp*(1-lp)/float64(probe.total()) + lc*(1-lc)/float64(cruise.total()))
	if lp-lc > max(h.p.kneeMinExtraLoss, 2*se) {
		// The probe rate does not fit: cap the estimate at what the cruise
		// phase delivered (its send rate less its own loss).
		ceiling := Bandwidth(float64(b.bandwidthEstimate()) * (1 - lc))
		if ceiling < minBps*BytesPerSecond {
			ceiling = minBps * BytesPerSecond
		}
		h.ceiling = ceiling
		h.increaseBackoff(h.p.kneeMaxBackoff)
		return
	}
	if h.ceiling != 0 {
		h.ceiling = 0
		h.backoff = 0
		h.skipLeft = 0
		return
	}
	h.backoff /= 2
}

// RateLimiter is a token bucket shared by connections; rate in bytes per
// second on the wire.
type RateLimiter struct {
	rate  uint64
	burst uint64

	access sync.Mutex
	tokens float64
	last   monotime.Time

	// Repairs of the FEC layer (Repair). It sends them as a generation
	// closes, ahead of any budget: they are owed, and what comes in pays for
	// them before it lets more data go.
	owed        float64
	repaired    uint64  // wire bytes of repairs since the last measurement
	repairShare float64 // of all wire bytes, a running mean

	// Connections that sent within shareIdle, and when their send rates
	// were last measured (share.go).
	shares     []*limiterShare
	measuredAt monotime.Time
}

// NewRateLimiter returns nil for 0 (no cap).
func NewRateLimiter(bytesPerSecond uint64) *RateLimiter {
	if bytesPerSecond == 0 {
		return nil
	}
	burst := bytesPerSecond * uint64(limiterBurstWindow) / uint64(time.Second)
	if minBurst := uint64(limiterMinBurst * congestion.MaxPacketBufferSize); burst < minBurst {
		burst = minBurst
	}
	return &RateLimiter{rate: bytesPerSecond, burst: burst, tokens: float64(burst)}
}

func (l *RateLimiter) refillLocked(now monotime.Time) {
	if l.last.IsZero() {
		l.last = now
		return
	}
	elapsed := now.Sub(l.last)
	if elapsed <= 0 {
		return
	}
	income := float64(l.rate) * elapsed.Seconds()
	paid := min(l.owed, income)
	l.owed -= paid
	l.tokens = math.Min(float64(l.burst), l.tokens+income-paid)
	l.last = now
}

func (l *RateLimiter) available(now monotime.Time, bytes uint64) bool {
	l.access.Lock()
	defer l.access.Unlock()
	l.refillLocked(now)
	return l.tokens >= float64(bytes)
}

// consume charges a packet of the connection share (nil: none) to the bucket.
func (l *RateLimiter) consume(share *limiterShare, now monotime.Time, bytes uint64) {
	l.access.Lock()
	defer l.access.Unlock()
	l.refillLocked(now)
	l.tokens -= float64(bytes)
	if share != nil {
		l.chargeLocked(share, now, bytes)
	}
	// Other connections may overdraw a little; do not let debt grow past one
	// burst, or a single connection would stall for long.
	if l.tokens < -float64(l.burst) {
		l.tokens = -float64(l.burst)
	}
}

// Repair charges one repair packet, sent already, to the bucket. A nil
// limiter has no cap.
func (l *RateLimiter) Repair(bytes uint64) {
	if l != nil {
		l.repairAt(monotime.Now(), bytes)
	}
}

func (l *RateLimiter) repairAt(now monotime.Time, bytes uint64) {
	l.access.Lock()
	defer l.access.Unlock()
	l.refillLocked(now)
	l.owed = min(l.owed+float64(bytes), float64(l.rate)*limiterMaxOwed.Seconds())
	l.repaired += bytes
}

// timeUntil is when bytes will be available, counted from the last update
// (never earlier than MinPacingDelay after it, so quic-go's send loop does
// not spin).
func (l *RateLimiter) timeUntil(bytes uint64) monotime.Time {
	l.access.Lock()
	defer l.access.Unlock()
	if l.tokens >= float64(bytes) {
		return monotime.Time(0)
	}
	wait := time.Duration((float64(bytes) - l.tokens + l.owed) / float64(l.rate) * float64(time.Second))
	return l.last.Add(max(wait, congestion.MinPacingDelay))
}
