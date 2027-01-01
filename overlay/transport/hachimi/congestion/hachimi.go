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
//  7. PROBE_RTT: to measure min_rtt anew, every 10 s, BBR lets the pipe run
//     empty, which stops a download for two round trips. Half a BDP in flight
//     empties the queue as well and keeps the data coming (as BBRv2).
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

	Trace bool // count what the sender waits for, see LimitsOf

	// Delays returns the queue account of the path in use, nil if the peer
	// does not report arrivals; then the round trip has to do.
	Delays func() *Delays

	// PathCap returns the self-found cap of the path in use, nil without FEC;
	// used with Tuning.SelfCap.
	PathCap func() *SelfCap

	// Speed is what earlier connections to the same place reached, and where
	// this one keeps its own; nil: neither.
	Speed *PathSpeed
	// PathLoss returns the peer's last report of loss, to remember with it; 0:
	// none. nil without FEC.
	PathLoss func() uint32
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

	// How a new connection finds its speed. Only the tests set these.
	StartupGain     float64 // pacing in startup (2.25)
	StartupCwndGain float64 // and the window (1.75)
	InitialWindow   int     // packets (32)

	SelfCap     bool    // see self_cap_ut.go; only the tests set it
	SelfCapSure float64 // see SelfCap.Sure
	Resume      bool    // see path_speed_ut.go; likewise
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
	probeRttGain     float64 // PROBE_RTT window, BDP; 0 = BBR's four packets
	brake            bool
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
		probeRttGain:     defaultProbeRttGain,
		brake:            !t.DisableBrake,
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
	profile.highGain = pick(options.Tuning.StartupGain, profile.highGain)
	profile.highCwndGain = pick(options.Tuning.StartupCwndGain, profile.highCwndGain)
	initialWindow := congestion.ByteCount(pick(options.Tuning.InitialWindow, initialCongestionWindowPackets))
	b := newBbrSender(initialMaxDatagramSize, initialWindow*initialMaxDatagramSize, congestion.MaxCongestionWindowPackets*initialMaxDatagramSize, profile)
	b.h.enabled = true
	b.h.limiter = options.Limiter
	if options.Trace {
		b.h.limits = new(limitClock)
	}
	if options.Limiter != nil {
		b.h.share = &limiterShare{}
		b.h.datagramOverhead = options.DatagramOverhead
	}
	b.h.p = options.params()
	b.h.delays = options.Delays
	b.h.speed = options.Speed
	b.h.pathLoss = options.PathLoss
	if options.Tuning.SelfCap {
		b.h.pathCap = options.PathCap
		b.h.selfCapSure = options.Tuning.SelfCapSure
		b.h.datagramOverhead = options.DatagramOverhead
	}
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
	defaultKneeMaxBackoff   = 64
	defaultKneeMinExtraLoss = 0.05
	defaultLossMaxRate      = 0.25
	defaultAckHeightMaxBDP  = 0.25
	defaultProbeRttGain     = 0.5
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

type hachimiState struct {
	// Off in a plain BbrSender (the baseline of the simulation test): every
	// hook then leaves BBR's behaviour unchanged.
	enabled bool

	// Snapshot for logs, see state.go.
	state          atomic.Pointer[State]
	statePublished monotime.Time
	limits         *limitClock // nil without Options.Trace
	sentPackets    uint64
	ackedPackets   uint64
	lostPackets    uint64

	speed            *PathSpeed
	pathCap          func() *SelfCap // nil: off
	pathLoss         func() uint32
	selfCapSure      float64
	selfCap          *RateLimiter // of it, in force
	limiter          *RateLimiter
	datagramOverhead uint64
	share            *limiterShare // this connection's part of limiter
	p                params

	// Phase each sent packet was paced in, by packet number; 0 = unknown.
	phases [phaseRingSize]sendPhase

	// Per-phase outcome counters for knee detection and loss estimation.
	knee [phaseCount]lossAccount
	loss lossAccount
	runs lossRuns

	// Loss rate of the path (EWMA), from drain-phase packets.
	lossRate float64

	// Cap on the bandwidth estimate set by knee detection; 0 = none.
	ceiling Bandwidth

	// Probe backoff: the next skipLeft probes are paced at 1.0.
	backoff  int
	skipLeft int

	// Round accounting for the delay brake.
	roundMinRtt     time.Duration
	roundMinGain    float64
	roundMaxGain    float64
	prevRoundCruise bool
	roundStart      monotime.Time
	roundStartAcked congestion.ByteCount
	roundAppLimited bool
	queuedRounds    int // eligible rounds in a row above the threshold
	delays          func() *Delays
	lastQueue       time.Duration // of the last round
	queueKnown      bool

	longerRounds int // in a row with a much longer RTT, see remeasureUT
	remeasure    bool
	remeasured   monotime.Time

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

// probeRttWindowUT is what PROBE_RTT keeps in flight, 0 for BBR's minimum. It
// never allows more than the sender had outside of PROBE_RTT.
func (b *bbrSender) probeRttWindowUT() congestion.ByteCount {
	if !b.h.enabled || b.h.p.probeRttGain == 0 {
		return 0
	}
	window := min(b.getTargetCongestionWindow(b.h.p.probeRttGain), b.congestionWindow)
	if b.InRecovery() {
		window = min(window, b.recoveryWindow)
	}
	return window
}

// onPacketSentUT tags the packet with its pacing phase and charges the
// shared rate limiter.
func (b *bbrSender) onPacketSentUT(sentTime monotime.Time, packetNumber congestion.PacketNumber, bytes congestion.ByteCount) {
	b.h.sentPackets++
	b.h.limits.advance(sentTime)
	defer b.publishStateUT(sentTime)
	*b.h.phaseSlot(packetNumber) = b.currentPhaseUT()
	if b.h.limiter != nil {
		b.h.limiter.consume(b.h.share, sentTime, b.wireSizeUT(bytes))
	}
	if b.h.selfCap != nil {
		b.h.selfCap.consume(nil, sentTime, b.wireSizeUT(bytes))
	}
}

func (b *bbrSender) hasLimiterBudgetUT(now monotime.Time) bool {
	size := b.wireSizeUT(b.maxDatagramSize)
	return (b.h.limiter == nil || b.h.limiter.available(now, size)) && (b.h.selfCap == nil || b.h.selfCap.available(now, size))
}

func (b *bbrSender) timeUntilSendUT(pacerTime monotime.Time) monotime.Time {
	for _, limiter := range [2]*RateLimiter{b.h.limiter, b.h.selfCap} {
		if limiter == nil {
			continue
		}
		if limiterTime := limiter.timeUntil(b.wireSizeUT(b.maxDatagramSize)); limiterTime.After(pacerTime) {
			pacerTime = limiterTime
		}
	}
	return pacerTime
}

// clampPacerUT keeps one connection's pacing rate within its share of
// max_rate (share.go).
func (b *bbrSender) clampPacerUT(bytesPerSecond congestion.ByteCount) congestion.ByteCount {
	if b.h.selfCap != nil {
		bytesPerSecond = max(min(bytesPerSecond, congestion.ByteCount(b.h.selfCap.rate)), minBps)
	}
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
	b.h.limits.advance(eventTime)
	defer b.publishStateUT(eventTime)
	if !b.h.enabled {
		return
	}
	b.selfCapUT()
	b.noteGainUT()
	for _, p := range ackedPackets {
		b.countOutcomeUT(p.PacketNumber, false)
	}
	b.h.runs.mark(lostPackets, func(pn congestion.PacketNumber) { *b.h.phaseSlot(pn) = phaseNone })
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
	b.h.knee[phase].add(pn, lost)
	if phase == phaseDrain && b.h.p.lossCompensation {
		b.h.loss.add(pn, lost)
		if b.h.loss.total() >= lossMinPackets {
			b.h.lossRate += (b.h.loss.rate() - b.h.lossRate) / 4
			b.h.lossRate = min(b.h.lossRate, b.h.p.lossMaxRate)
			if b.h.lossRate < 0.001 {
				b.h.lossRate = 0
			}
			if b.h.share != nil {
				b.h.share.setLoss(b.h.lossRate)
			}
			b.h.loss = lossAccount{}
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
	queue, known := h.queueUT()
	if !known {
		queue = h.roundMinRtt - b.minRtt
	}
	if eligible && queue > h.p.brakeThreshold(b.minRtt)-b.minRtt {
		h.queuedRounds++
		if rate := BandwidthFromDelta(delivered, elapsed); h.queuedRounds >= brakeRounds && rate < b.bandwidthEstimate() {
			b.brakeUT(now, rate)
		}
	} else {
		h.queuedRounds = 0
	}
	b.watchLengthUT(now)
	b.rememberUT()
	h.roundMinGain = b.pacingGain
	h.roundMaxGain = b.pacingGain
	h.roundMinRtt = 0
	h.roundStart = now
	h.roundStartAcked = b.sampler.TotalBytesAcked()
	h.roundAppLimited = false
}

// queueUT is the smallest queue on the way to the peer in the last round, if
// the peer reports arrivals.
func (h *hachimiState) queueUT() (queue time.Duration, known bool) {
	if h.delays == nil {
		return 0, false
	}
	h.lastQueue, h.queueKnown = h.delays().Round()
	return h.lastQueue, h.queueKnown
}

// watchLengthUT looks for a path that became much longer. The window is made
// for the old length and lets through only a part of the rate, until min_rtt
// expires. No queue of ours explains an RTT beyond the window's 1.5 BDP and the
// ACK allowance: measure now.
func (b *bbrSender) watchLengthUT(now monotime.Time) {
	h := &b.h
	if b.mode != bbrModeProbeBw || b.minRtt == 0 || h.roundMinRtt < b.minRtt*7/4+h.p.queueTarget {
		h.longerRounds = 0
		return
	}
	if h.longerRounds++; h.longerRounds < 2 || !h.remeasured.IsZero() && now.Sub(h.remeasured) < 5*time.Second {
		return
	}
	h.longerRounds = 0
	h.remeasure, h.remeasured = true, now
	b.minRtt, b.minRttTimestamp = h.roundMinRtt, now
}

// remeasureUT tells once that PROBE_RTT should begin.
func (b *bbrSender) remeasureUT() bool {
	due := b.h.remeasure
	b.h.remeasure = false
	return due
}

// brakeUT lowers the estimate to what a round delivered, below it.
func (b *bbrSender) brakeUT(now monotime.Time, delivered Bandwidth) {
	least := Bandwidth(brakeMinShare * float64(b.bandwidthEstimate()))
	b.maxBandwidth.Reset(max(delivered, least), b.roundTripCount)
	b.h.queuedRounds = 0
	b.h.increaseBackoff(b.h.p.brakeMaxBackoff)
	// Drain the queue now: the 0.75 phase, then cruise.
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
		if b.h.skipLeft > 0 {
			b.h.skipLeft--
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
	h.knee = [phaseCount]lossAccount{}
	if !h.p.knee {
		return
	}
	if probe.exceeds(&cruise, h.p.kneeMinExtraLoss) {
		// The probe rate does not fit: cap the estimate at what the cruise
		// phase delivered (its send rate less its own loss).
		ceiling := Bandwidth(float64(b.bandwidthEstimate()) * (1 - cruise.rate()))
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
