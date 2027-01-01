package congestion

import (
	"container/heap"
	"math"
	"math/rand"
	"slices"
	"testing"
	"time"

	"github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/quic-go/monotime"
)

// A discrete-event model of bulk senders behind one bottleneck: random loss,
// an optional policer, a FIFO queue with a byte limit, propagation delay with
// optional jitter, and optional ACK aggregation. A sender can also turn from
// bulk to short responses. Each case logs plain BBR (standard profile, no
// hachimi hooks) next to hachimi, so a failure shows how far off it is.

const simPacketSize = congestion.ByteCount(1200)

type simPath struct {
	rate         float64 // bottleneck, bytes per second
	buffer       float64 // queue limit, bytes
	oneWay       time.Duration
	loss         float64       // random loss before the bottleneck
	lossRun      float64       // how many are lost each time, on average; 0 = 1
	policerRate  float64       // bytes per second, 0 = none
	policerSize  float64       // bucket depth, bytes
	policerUntil time.Duration // 0 = always
	ackEvery     time.Duration
	jitter       time.Duration // extra delay, a new value up to this every simJitterEvery
	wakeLate     time.Duration // the sender's timer fires up to this much late

	// Bulk until bulkUntil, then burstBytes every burstEvery; 0 = bulk only.
	bulkUntil  time.Duration
	burstEvery time.Duration
	burstBytes congestion.ByteCount

	onAck func(now time.Duration)

	cutFrom, cutUntil time.Duration // nothing arrives
	longerAt          time.Duration // when longerBy is added one way
	longerBy          time.Duration
	wayBack           func(now time.Duration) time.Duration // queue that the ACKs wait in

	seed int64 // added to the seeds of the random sources
}

// The delay holds for a few rounds, like a radio or a busy router.
const simJitterEvery = 200 * time.Millisecond

type simResult struct {
	goodput    float64 // bytes per second delivered after warm-up
	queueP50   time.Duration
	queueP90   time.Duration
	lossRate   float64 // dropped / sent after warm-up
	lateLoss   float64 // the same over the last third of the run
	perFlowOut []float64
}

type simEventKind int

const (
	simSend simEventKind = iota
	simArrive
	simAck
	simTick
	simBurst
)

// simTickEvery runs the time-based loss detection that stands in for
// quic-go's PTO, so a window lost entirely does not stall the model.
const simTickEvery = 50 * time.Millisecond

type simEvent struct {
	at   time.Duration
	seq  uint64
	kind simEventKind
	flow int
	pn   congestion.PacketNumber
	pns  []congestion.PacketNumber
}

type simQueue []*simEvent

func (q simQueue) Len() int { return len(q) }
func (q simQueue) Less(i, j int) bool {
	if q[i].at != q[j].at {
		return q[i].at < q[j].at
	}
	return q[i].seq < q[j].seq
}
func (q simQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *simQueue) Push(x any)   { *q = append(*q, x.(*simEvent)) }
func (q *simQueue) Pop() any {
	old := *q
	e := old[len(old)-1]
	*q = old[:len(old)-1]
	return e
}

type simRTT struct {
	min, latest, smoothed time.Duration
}

func (r *simRTT) MinRTT() time.Duration                { return r.min }
func (r *simRTT) LatestRTT() time.Duration             { return r.latest }
func (r *simRTT) SmoothedRTT() time.Duration           { return r.smoothed }
func (r *simRTT) MeanDeviation() time.Duration         { return 0 }
func (r *simRTT) MaxAckDelay() time.Duration           { return 0 }
func (r *simRTT) PTO(bool) time.Duration               { return 3 * r.smoothed }
func (r *simRTT) UpdateRTT(sendDelta, _ time.Duration) { r.update(sendDelta) }
func (r *simRTT) SetMaxAckDelay(time.Duration)         {}
func (r *simRTT) SetInitialRTT(time.Duration)          {}

func (r *simRTT) update(sample time.Duration) {
	r.latest = sample
	if r.min == 0 || sample < r.min {
		r.min = sample
	}
	if r.smoothed == 0 {
		r.smoothed = sample
	} else {
		r.smoothed = (7*r.smoothed + sample) / 8
	}
}

type simSent struct {
	at    time.Duration
	bytes congestion.ByteCount
}

type simFlow struct {
	cc          congestion.CongestionControlEx
	rtt         simRTT
	nextPN      congestion.PacketNumber
	outstanding map[congestion.PacketNumber]simSent
	order       []congestion.PacketNumber
	inFlight    congestion.ByteCount
	sendPending bool
	lastAck     *simEvent
	delivered   float64

	pending      congestion.ByteCount // left to send after bulkUntil
	appLimited   bool
	appLimitedAt time.Duration

	ackedAt time.Duration
	delays  Delays
	reports []simReport
}

// simReport is a one-way delay as the peer reports it, known at the time at.
type simReport struct{ at, delay time.Duration }

type simulator struct {
	path     simPath
	random   *rand.Rand
	queue    simQueue
	seq      uint64
	now      time.Duration
	flows    []*simFlow
	queueEnd time.Duration // when the bottleneck finishes its backlog
	tokens   float64
	tokensAt time.Duration

	runLeft      int
	jitterRandom *rand.Rand
	lateRandom   *rand.Rand
	jitterUntil  time.Duration
	jitterNow    time.Duration
	lastArrival  time.Duration

	warmup, lateFrom time.Duration
	sent, dropped    int
	lateSent         int
	lateDropped      int
	delays           []time.Duration
}

const simEpoch = monotime.Time(int64(time.Hour))

func (s *simulator) mono(t time.Duration) monotime.Time {
	return simEpoch.Add(t)
}

func (s *simulator) schedule(e *simEvent) {
	s.seq++
	e.seq = s.seq
	heap.Push(&s.queue, e)
}

func (s *simulator) bulk() bool {
	return s.path.burstEvery == 0 || s.now < s.path.bulkUntil
}

func (s *simulator) trySend(index int) {
	f := s.flows[index]
	for {
		hasData := s.bulk() || f.pending > 0
		if !f.cc.CanSend(f.inFlight) {
			f.appLimited = false
			return // the next ACK calls again
		}
		now := s.mono(s.now)
		if !f.cc.HasPacingBudget(now) {
			f.appLimited = false
			if f.sendPending || !hasData {
				return
			}
			next := f.cc.TimeUntilSend(f.inFlight)
			at := time.Duration(next - simEpoch)
			if next.IsZero() || at <= s.now {
				at = s.now + congestion.MinPacingDelay
			}
			if s.path.wakeLate > 0 {
				at += time.Duration(s.lateRandom.Int63n(int64(s.path.wakeLate)))
			}
			f.sendPending = true
			s.schedule(&simEvent{at: at, kind: simSend, flow: index})
			return
		}
		// As quic-go: only a pause that began with room to send is reported,
		// at the next packet.
		if !hasData {
			if !f.appLimited {
				f.appLimited, f.appLimitedAt = true, s.now
			}
			return
		}
		if f.appLimited && s.now-f.appLimitedAt >= 2*time.Millisecond {
			f.cc.OnAppLimited(f.inFlight)
		}
		f.appLimited = false
		if !s.bulk() {
			f.pending -= min(f.pending, simPacketSize)
		}
		pn := f.nextPN
		f.nextPN++
		f.cc.OnPacketSent(now, f.inFlight, pn, simPacketSize, true)
		f.outstanding[pn] = simSent{at: s.now, bytes: simPacketSize}
		f.order = append(f.order, pn)
		f.inFlight += simPacketSize
		s.forward(index, pn)
	}
}

// forward runs a packet through loss, policer and queue.
func (s *simulator) forward(flow int, pn congestion.PacketNumber) {
	counted := s.now >= s.warmup
	late := s.now >= s.lateFrom
	if counted {
		s.sent++
	}
	if late {
		s.lateSent++
	}
	drop := func() {
		if counted {
			s.dropped++
		}
		if late {
			s.lateDropped++
		}
	}
	if s.now >= s.path.cutFrom && s.now < s.path.cutUntil {
		drop()
		return
	}
	if s.runLeft > 0 || s.random.Float64() < s.path.loss {
		if s.runLeft > 0 {
			s.runLeft--
		} else if s.path.lossRun > 1 {
			s.runLeft = int(s.random.ExpFloat64() * (s.path.lossRun - 1))
		}
		drop()
		return
	}
	size := float64(simPacketSize)
	if s.path.policerRate > 0 && (s.path.policerUntil == 0 || s.now < s.path.policerUntil) {
		s.tokens += s.path.policerRate * (s.now - s.tokensAt).Seconds()
		s.tokens = min(s.tokens, s.path.policerSize)
		s.tokensAt = s.now
		if s.tokens < size {
			drop()
			return
		}
		s.tokens -= size
	}
	wait := max(s.queueEnd-s.now, 0)
	if wait.Seconds()*s.path.rate+size > s.path.buffer {
		drop()
		return
	}
	if counted {
		s.delays = append(s.delays, wait)
	}
	s.queueEnd = s.now + wait + time.Duration(size/s.path.rate*float64(time.Second))
	s.lastArrival = max(s.lastArrival, s.queueEnd+s.path.oneWay+s.extraDelay())
	s.schedule(&simEvent{at: s.lastArrival, kind: simArrive, flow: flow, pn: pn})
}

func (s *simulator) extraDelay() time.Duration {
	if s.path.longerAt > 0 && s.now >= s.path.longerAt {
		return s.path.longerBy
	}
	if s.path.jitter > 0 && s.now >= s.jitterUntil {
		s.jitterNow = time.Duration(s.jitterRandom.Float64() * float64(s.path.jitter))
		s.jitterUntil = s.now + simJitterEvery
	}
	return s.jitterNow
}

// resend puts lost data back in front of a sender of short responses.
func (s *simulator) resend(f *simFlow, lost []congestion.LostPacketInfo) {
	if s.bulk() {
		return
	}
	for _, p := range lost {
		f.pending += p.BytesLost
	}
}

func (s *simulator) arrive(e *simEvent) {
	f := s.flows[e.flow]
	if s.now >= s.warmup {
		f.delivered += float64(simPacketSize)
	}
	ackAt := s.now
	if s.path.ackEvery > 0 {
		ackAt = (s.now/s.path.ackEvery + 1) * s.path.ackEvery
	}
	ackAt += s.path.oneWay
	if s.path.wayBack != nil {
		ackAt = max(ackAt+s.path.wayBack(s.now), f.ackedAt) // in order
		f.ackedAt = ackAt
	}
	if sent, ok := f.outstanding[e.pn]; ok && e.pn%16 == 0 {
		f.reports = append(f.reports, simReport{ackAt, s.now - sent.at})
	}
	if f.lastAck != nil && f.lastAck.at == ackAt {
		f.lastAck.pns = append(f.lastAck.pns, e.pn)
		return
	}
	f.lastAck = &simEvent{at: ackAt, kind: simAck, flow: e.flow, pns: []congestion.PacketNumber{e.pn}}
	s.schedule(f.lastAck)
}

func (s *simulator) ack(e *simEvent) {
	f := s.flows[e.flow]
	if f.lastAck == e {
		f.lastAck = nil
	}
	now := s.mono(s.now)
	for len(f.reports) > 0 && f.reports[0].at <= s.now {
		f.delays.Add(time.Unix(0, 0).Add(s.now), f.reports[0].delay-time.Hour) // the clocks do not agree
		f.reports = f.reports[1:]
	}
	priorInFlight := f.inFlight
	var acked []congestion.AckedPacketInfo
	var largest congestion.PacketNumber = -1
	for _, pn := range e.pns {
		sent, ok := f.outstanding[pn]
		if !ok {
			continue
		}
		delete(f.outstanding, pn)
		f.inFlight -= sent.bytes
		acked = append(acked, congestion.AckedPacketInfo{PacketNumber: pn, BytesAcked: sent.bytes, ReceivedTime: now, SentTime: s.mono(sent.at)})
		if pn > largest {
			largest = pn
			f.rtt.update(s.now - sent.at)
		}
	}
	slices.SortFunc(acked, func(a, b congestion.AckedPacketInfo) int { return int(a.PacketNumber - b.PacketNumber) })
	// Packet threshold 3, as quic-go.
	var lost []congestion.LostPacketInfo
	for len(f.order) > 0 && f.order[0] < largest-2 {
		pn := f.order[0]
		f.order = f.order[1:]
		if sent, ok := f.outstanding[pn]; ok {
			delete(f.outstanding, pn)
			f.inFlight -= sent.bytes
			lost = append(lost, congestion.LostPacketInfo{PacketNumber: pn, BytesLost: sent.bytes})
		}
	}
	for len(f.order) > 0 {
		if _, ok := f.outstanding[f.order[0]]; ok {
			break
		}
		f.order = f.order[1:]
	}
	if len(acked) == 0 && len(lost) == 0 {
		return
	}
	f.cc.OnCongestionEventEx(priorInFlight, now, acked, lost)
	if len(f.order) > 0 {
		f.cc.OnPacketsLost(f.order[0])
	}
	if s.path.onAck != nil {
		s.path.onAck(s.now)
	}
	s.resend(f, lost)
	s.trySend(e.flow)
}

func (s *simulator) tick() {
	for index, f := range s.flows {
		timeout := max(3*f.rtt.smoothed, 100*time.Millisecond)
		if f.rtt.smoothed == 0 {
			// No sample yet: a timeout under the path's RTT would declare
			// every packet lost before its ACK, and ACKs of lost packets
			// never give a sample (quic-go starts from 3 × 333 ms).
			timeout = time.Second
		}
		priorInFlight := f.inFlight
		var lost []congestion.LostPacketInfo
		for len(f.order) > 0 {
			pn := f.order[0]
			sent, ok := f.outstanding[pn]
			if ok && s.now-sent.at < timeout {
				break
			}
			f.order = f.order[1:]
			if ok {
				delete(f.outstanding, pn)
				f.inFlight -= sent.bytes
				lost = append(lost, congestion.LostPacketInfo{PacketNumber: pn, BytesLost: sent.bytes})
			}
		}
		if len(lost) > 0 {
			f.cc.OnCongestionEventEx(priorInFlight, s.mono(s.now), nil, lost)
			s.resend(f, lost)
			s.trySend(index)
		}
	}
	s.schedule(&simEvent{at: s.now + simTickEvery, kind: simTick})
}

func runSim(path simPath, duration time.Duration, makeCC []func() congestion.CongestionControlEx) simResult {
	s := &simulator{
		path:     path,
		random:   rand.New(rand.NewSource(1 + path.seed)),
		warmup:   duration / 4,
		lateFrom: duration * 2 / 3,
		tokens:   path.policerSize,

		jitterRandom: rand.New(rand.NewSource(2 + path.seed)),
		lateRandom:   rand.New(rand.NewSource(3 + path.seed)),
	}
	for _, newCC := range makeCC {
		f := &simFlow{cc: newCC(), outstanding: make(map[congestion.PacketNumber]simSent)}
		f.cc.SetRTTStatsProvider(&f.rtt)
		if b, ok := f.cc.(*bbrSender); ok && b.h.enabled {
			b.h.delays = func() *Delays { return &f.delays }
		}
		s.flows = append(s.flows, f)
	}
	for i := range s.flows {
		s.trySend(i)
	}
	s.schedule(&simEvent{at: simTickEvery, kind: simTick})
	if path.burstEvery > 0 {
		s.schedule(&simEvent{at: path.bulkUntil + path.burstEvery, kind: simBurst})
	}
	for s.queue.Len() > 0 {
		e := heap.Pop(&s.queue).(*simEvent)
		if e.at > duration {
			break
		}
		s.now = e.at
		switch e.kind {
		case simSend:
			s.flows[e.flow].sendPending = false
			s.trySend(e.flow)
		case simArrive:
			s.arrive(e)
		case simAck:
			s.ack(e)
		case simTick:
			s.tick()
		case simBurst:
			for i, f := range s.flows {
				f.pending += path.burstBytes
				s.trySend(i)
			}
			s.schedule(&simEvent{at: s.now + path.burstEvery, kind: simBurst})
		}
	}
	measured := (duration - s.warmup).Seconds()
	var r simResult
	for _, f := range s.flows {
		r.goodput += f.delivered / measured
		r.perFlowOut = append(r.perFlowOut, f.delivered/measured)
	}
	if s.sent > 0 {
		r.lossRate = float64(s.dropped) / float64(s.sent)
	}
	if s.lateSent > 0 {
		r.lateLoss = float64(s.lateDropped) / float64(s.lateSent)
	}
	if len(s.delays) > 0 {
		slices.Sort(s.delays)
		r.queueP50 = s.delays[len(s.delays)/2]
		r.queueP90 = s.delays[len(s.delays)*9/10]
	}
	return r
}

func mbps(n float64) float64 { return n * 1e6 / 8 }

func newHachimiCC(limiter *RateLimiter) func() congestion.CongestionControlEx {
	return func() congestion.CongestionControlEx {
		return NewSender(simPacketSize, Options{Limiter: limiter})
	}
}

func newPlainBBR() congestion.CongestionControlEx {
	return NewBbrSenderWithProfile(simPacketSize, ProfileStandard)
}

func logSim(t *testing.T, name string, r simResult, bottleneck float64) {
	t.Logf("%-8s goodput %5.1f%% of %.0f Mbit/s, queue p50 %v p90 %v, loss %.2f%% (last third %.2f%%)",
		name, r.goodput/bottleneck*100, bottleneck*8/1e6, r.queueP50.Round(time.Millisecond), r.queueP90.Round(time.Millisecond),
		r.lossRate*100, r.lateLoss*100)
}

// A deep buffer and aggregated ACKs: BBR overestimates and fills the queue.
func TestHachimiSimDeepBuffer(t *testing.T) {
	path := simPath{rate: mbps(20), buffer: mbps(20) * 1, oneWay: 40 * time.Millisecond, ackEvery: 20 * time.Millisecond}
	duration := 40 * time.Second
	logSim(t, "bbr", runSim(path, duration, []func() congestion.CongestionControlEx{newPlainBBR}), path.rate)
	r := runSim(path, duration, []func() congestion.CongestionControlEx{newHachimiCC(nil)})
	logSim(t, "hachimi", r, path.rate)
	if r.queueP90 > 60*time.Millisecond {
		t.Errorf("queue p90 %v, want at most 60ms", r.queueP90)
	}
	if r.goodput < 0.85*path.rate {
		t.Errorf("goodput %.1f%% of the bottleneck, want at least 85%%", r.goodput/path.rate*100)
	}
}

// A long path in front of a deep buffer (a home uplink 240 ms from the
// server): the brake must hold the queue near its 30 ms cap, not a share of
// min_rtt (first field test: +66 ms on such an upload).
func TestHachimiSimLongPath(t *testing.T) {
	path := simPath{rate: mbps(40), buffer: mbps(40) * 1, oneWay: 120 * time.Millisecond, ackEvery: 20 * time.Millisecond}
	duration := 60 * time.Second
	logSim(t, "bbr", runSim(path, duration, []func() congestion.CongestionControlEx{newPlainBBR}), path.rate)
	r := runSim(path, duration, []func() congestion.CongestionControlEx{newHachimiCC(nil)})
	logSim(t, "hachimi", r, path.rate)
	// 30 ms cap + 20 ms between ACKs; runs measured 43-45.04 ms, and the old
	// brake (min_rtt × 1.25 + 10 ms) gave 70.
	if r.queueP90 > 50*time.Millisecond {
		t.Errorf("queue p90 %v, want at most 50ms", r.queueP90)
	}
	if r.goodput < 0.8*path.rate {
		t.Errorf("goodput %.1f%% of the bottleneck, want at least 80%%", r.goodput/path.rate*100)
	}
}

// Random loss on the path: hachimi should keep the link busy.
func TestHachimiSimRandomLoss(t *testing.T) {
	path := simPath{rate: mbps(20), buffer: mbps(20) * 0.1, oneWay: 40 * time.Millisecond, loss: 0.10}
	duration := 40 * time.Second
	logSim(t, "bbr", runSim(path, duration, []func() congestion.CongestionControlEx{newPlainBBR}), path.rate)
	r := runSim(path, duration, []func() congestion.CongestionControlEx{newHachimiCC(nil)})
	logSim(t, "hachimi", r, path.rate)
	if r.goodput < 0.80*path.rate {
		t.Errorf("goodput %.1f%% of the bottleneck, want at least 80%%", r.goodput/path.rate*100)
	}
}

// Timers up to 4 ms late and an ACK only every 20 ms, on a fast path: what the
// pacer holds back while the sender sleeps must go out when it wakes. With
// 2 ms worth of tokens the goodput was 24%, with 4 ms 96%.
func TestHachimiSimLateTimers(t *testing.T) {
	path := simPath{rate: mbps(200), buffer: mbps(200) * 0.1, oneWay: 30 * time.Millisecond, loss: 0.01, ackEvery: 20 * time.Millisecond, wakeLate: 4 * time.Millisecond}
	duration := 10 * time.Second
	logSim(t, "bbr", runSim(path, duration, []func() congestion.CongestionControlEx{newPlainBBR}), path.rate)
	r := runSim(path, duration, []func() congestion.CongestionControlEx{newHachimiCC(nil)})
	logSim(t, "hachimi", r, path.rate)
	if r.goodput < 0.85*path.rate {
		t.Errorf("goodput %.1f%% of the bottleneck, want at least 85%%", r.goodput/path.rate*100)
	}
}

// A 20 Mbit/s policer on a 100 Mbit/s path: probing above it only loses.
func TestHachimiSimPolicer(t *testing.T) {
	path := simPath{
		rate: mbps(100), buffer: mbps(100) * 0.05, oneWay: 40 * time.Millisecond,
		policerRate: mbps(20), policerSize: 32 * 1024,
	}
	duration := 60 * time.Second
	logSim(t, "bbr", runSim(path, duration, []func() congestion.CongestionControlEx{newPlainBBR}), path.policerRate)
	r := runSim(path, duration, []func() congestion.CongestionControlEx{newHachimiCC(nil)})
	logSim(t, "hachimi", r, path.policerRate)
	if r.lateLoss > 0.03 {
		t.Errorf("loss in the last third %.2f%%, want at most 3%%", r.lateLoss*100)
	}
	if r.goodput < 0.75*path.policerRate {
		t.Errorf("goodput %.1f%% of the policer rate, want at least 75%%", r.goodput/path.policerRate*100)
	}
}

// RTT that varies on its own: the brake must not take it for a queue and give
// the bandwidth away.
func TestHachimiSimJitter(t *testing.T) {
	path := simPath{rate: mbps(40), buffer: mbps(40) * 0.2, oneWay: 47 * time.Millisecond, loss: 0.01, jitter: 45 * time.Millisecond}
	duration := 60 * time.Second
	logSim(t, "bbr", runSim(path, duration, []func() congestion.CongestionControlEx{newPlainBBR}), path.rate)
	logSim(t, "no brake", runSim(path, duration, []func() congestion.CongestionControlEx{func() congestion.CongestionControlEx {
		return NewSender(simPacketSize, Options{Tuning: Tuning{DisableBrake: true}})
	}}), path.rate)
	r := runSim(path, duration, []func() congestion.CongestionControlEx{newHachimiCC(nil)})
	logSim(t, "hachimi", r, path.rate)
	if r.goodput < 0.75*path.rate {
		t.Errorf("goodput %.1f%% of the bottleneck, want at least 75%%", r.goodput/path.rate*100)
	}
}

// Short responses after a bulk transfer say nothing about the path: the
// estimate must survive them, or the next transfer starts slowly.
func TestHachimiSimShortResponses(t *testing.T) {
	path := simPath{
		rate: mbps(40), buffer: mbps(40) * 0.2, oneWay: 47 * time.Millisecond, loss: 0.02, jitter: 45 * time.Millisecond,
		bulkUntil: 10 * time.Second, burstEvery: 400 * time.Millisecond, burstBytes: 100_000,
	}
	lowest := func(newCC func() congestion.CongestionControlEx) float64 {
		var b *bbrSender
		low := math.Inf(1)
		path.onAck = func(now time.Duration) {
			if now > path.bulkUntil {
				low = min(low, float64(b.bandwidthEstimate())/float64(BytesPerSecond))
			}
		}
		runSim(path, 60*time.Second, []func() congestion.CongestionControlEx{func() congestion.CongestionControlEx {
			b = newCC().(*bbrSender)
			return b
		}})
		return low
	}
	t.Logf("bbr      lowest estimate %.1f Mbit/s", lowest(newPlainBBR)*8/1e6)
	low := lowest(newHachimiCC(nil))
	t.Logf("hachimi  lowest estimate %.1f Mbit/s", low*8/1e6)
	if low < 0.6*path.rate {
		t.Errorf("the estimate fell to %.1f Mbit/s on a 40 Mbit/s path, want at least 24", low*8/1e6)
	}
}

// A deep token bucket runs dry after about a second and the path drops from 40
// to 8 Mbit/s under load: the estimate must follow within seconds.
func TestHachimiSimSlowdown(t *testing.T) {
	path := simPath{rate: mbps(40), buffer: mbps(40) * 0.1, oneWay: 47 * time.Millisecond, loss: 0.01, policerRate: mbps(8), policerSize: 5_000_000}
	var b *bbrSender
	low := math.Inf(1)
	path.onAck = func(now time.Duration) {
		if now > 2*time.Second && now < 6*time.Second {
			low = min(low, float64(b.bandwidthEstimate())/float64(BytesPerSecond))
		}
	}
	logSim(t, "bbr", runSim(path, 60*time.Second, []func() congestion.CongestionControlEx{func() congestion.CongestionControlEx {
		b = newPlainBBR().(*bbrSender)
		return b
	}}), path.policerRate)
	t.Logf("bbr      lowest estimate from 2 s to 6 s: %.1f Mbit/s", low*8/1e6)
	low = math.Inf(1)
	r := runSim(path, 60*time.Second, []func() congestion.CongestionControlEx{func() congestion.CongestionControlEx {
		b = NewSender(simPacketSize, Options{}).(*bbrSender)
		return b
	}})
	logSim(t, "hachimi", r, path.policerRate)
	t.Logf("hachimi  lowest estimate from 2 s to 6 s: %.1f Mbit/s", low*8/1e6)
	if low > 1.5*path.policerRate {
		t.Errorf("the estimate stayed at %.1f Mbit/s on a path cut to 8 Mbit/s, want at most 12", low*8/1e6)
	}
	if r.goodput < 0.8*path.policerRate {
		t.Errorf("goodput %.1f%% of the policer rate, want at least 80%%", r.goodput/path.policerRate*100)
	}
}

// A steady download, 60 s: every 10 s BBR measures min_rtt anew, and with its
// window of four packets nothing arrives for most of a second (field test: ten
// times in two minutes). Half a BDP must keep the data coming and still empty
// the queue, or the new min_rtt would include it and the brake would act late.
func TestHachimiSimMinRTTProbe(t *testing.T) {
	const (
		settled = 15 * time.Second
		bin     = 500 * time.Millisecond
		watch   = 1500 * time.Millisecond // a probe and the refill after it
	)
	type outcome struct {
		goodput  float64
		queueP90 time.Duration
		share    float64       // of the estimate, in the slowest bin of any probe
		minRtt   time.Duration // highest outside of PROBE_RTT
		probes   int           // fewest in one run
		estimate float64       // lowest at the start of a probe, bytes per second
	}
	run := func(path simPath, gain float64) outcome {
		o := outcome{share: math.Inf(1), estimate: math.Inf(1)}
		var b *bbrSender
		var binStart, acked congestion.ByteCount
		var probeAt time.Duration
		var estimate float64
		binEnd := settled
		path.onAck = func(now time.Duration) {
			for now >= binEnd {
				if probeAt > 0 && binEnd > probeAt && binEnd-bin < probeAt+watch {
					o.share = min(o.share, float64(acked-binStart)/bin.Seconds()/estimate)
				}
				binStart = acked
				binEnd += bin
			}
			acked = b.sampler.TotalBytesAcked()
			if now < settled {
				return
			}
			if b.mode != bbrModeProbeRtt {
				o.minRtt = max(o.minRtt, b.minRtt)
			} else if probeAt == 0 || now-probeAt > 5*time.Second {
				probeAt = now
				estimate = float64(b.bandwidthEstimate()) / float64(BytesPerSecond)
				o.estimate = min(o.estimate, estimate)
				o.probes++
			}
		}
		r := runSim(path, 60*time.Second, []func() congestion.CongestionControlEx{func() congestion.CongestionControlEx {
			b = NewSender(simPacketSize, Options{}).(*bbrSender)
			b.h.p.probeRttGain = gain
			return b
		}})
		o.goodput, o.queueP90 = r.goodput, r.queueP90
		return o
	}
	// Means of goodput and queue, the worst of the rest. One run at a time:
	// the tests next to this one measure time.
	runs := func(path simPath, gain float64, count int) outcome {
		results := make([]outcome, count)
		for i := range results {
			path.seed = int64(i) * 10
			results[i] = run(path, gain)
		}
		sum := results[0]
		for _, o := range results[1:] {
			sum.goodput += o.goodput
			sum.queueP90 += o.queueP90
			sum.share = min(sum.share, o.share)
			sum.minRtt = max(sum.minRtt, o.minRtt)
			sum.probes = min(sum.probes, o.probes)
			sum.estimate = min(sum.estimate, o.estimate)
		}
		sum.goodput /= float64(count)
		sum.queueP90 /= time.Duration(count)
		return sum
	}
	for _, c := range []struct {
		name     string
		runs     int
		probes   int           // at least; jitter finds a new minimum without them
		queueP90 time.Duration // at most
		path     simPath
	}{
		{"repaired", 2, 3, 75 * time.Millisecond, simPath{rate: mbps(35), buffer: mbps(35) * 0.2, oneWay: 145 * time.Millisecond, loss: 0.01}},
		// BBR starts its cycles at random, and at such a loss much hangs on it:
		// means of two runs are 1.5 Mbit/s apart, half of what there is to see.
		{"loss", 8, 3, 75 * time.Millisecond, simPath{rate: mbps(35), buffer: mbps(35) * 0.2, oneWay: 145 * time.Millisecond, loss: 0.15}},
		{"queue", 1, 3, 75 * time.Millisecond, simPath{rate: mbps(40), buffer: mbps(40) * 1, oneWay: 120 * time.Millisecond, ackEvery: 20 * time.Millisecond}},
		{"jitter", 4, 1, 110 * time.Millisecond, simPath{rate: mbps(40), buffer: mbps(40) * 0.2, oneWay: 47 * time.Millisecond, loss: 0.01, jitter: 45 * time.Millisecond}},
	} {
		show := func(name string, o outcome) {
			t.Logf("%-8s %-9s goodput %4.1f Mbit/s, queue p90 %v, slowest half second of a probe %3.0f%% of the estimate (at least %.1f Mbit/s), min_rtt at most %v, %d probes",
				c.name, name, o.goodput*8/1e6, o.queueP90.Round(time.Millisecond), o.share*100, o.estimate*8/1e6, o.minRtt.Round(time.Millisecond), o.probes)
		}
		before := runs(c.path, 0, c.runs)
		show("4 packets", before)
		after := runs(c.path, defaultProbeRttGain, c.runs)
		show("half BDP", after)
		if after.probes < c.probes {
			t.Errorf("%s: %d probes in 45 s, want at least %d", c.name, after.probes, c.probes)
		}
		if after.share < 0.25 {
			t.Errorf("%s: %.0f%% of the estimate in the slowest half second of a probe, want at least 25%%", c.name, after.share*100)
		}
		if after.goodput < 0.98*before.goodput {
			t.Errorf("%s: goodput %.1f Mbit/s, less than %.1f with BBR's window", c.name, after.goodput*8/1e6, before.goodput*8/1e6)
		}
		// Not against BBR's window: the fuller link has the longer queue.
		if after.queueP90 > c.queueP90 {
			t.Errorf("%s: queue p90 %v, want at most %v", c.name, after.queueP90, c.queueP90)
		}
		// Where the delay jumps, the one moment that it is low has to meet the
		// empty queue: the worst of the runs is a few milliseconds later. A
		// queue that stays is 40 ms or more.
		limit := 2*c.path.oneWay + c.path.ackEvery + c.path.jitter + 5*time.Millisecond
		if c.path.jitter > 0 {
			limit += 10 * time.Millisecond
		}
		if after.minRtt > limit {
			t.Errorf("%s: min_rtt %v, want at most %v: the queue was not empty", c.name, after.minRtt, limit)
		}
	}
}

// Two connections share one max_rate of 10 Mbit/s on a 100 Mbit/s path.
func TestHachimiSimMaxRate(t *testing.T) {
	path := simPath{rate: mbps(100), buffer: mbps(100) * 0.1, oneWay: 20 * time.Millisecond}
	limit := mbps(10)
	limiter := NewRateLimiter(uint64(limit))
	r := runSim(path, 20*time.Second, []func() congestion.CongestionControlEx{newHachimiCC(limiter), newHachimiCC(limiter)})
	t.Logf("goodput %.2f Mbit/s (flows %.2f, %.2f), queue p90 %v",
		r.goodput*8/1e6, r.perFlowOut[0]*8/1e6, r.perFlowOut[1]*8/1e6, r.queueP90.Round(time.Millisecond))
	// The limit counts IP and UDP headers; goodput counts payload.
	wire := r.goodput * float64(simPacketSize+wireOverhead) / float64(simPacketSize)
	if wire > limit*1.05 {
		t.Errorf("wire rate %.2f Mbit/s, want at most 10.5", wire*8/1e6)
	}
	if wire < limit*0.80 {
		t.Errorf("wire rate %.2f Mbit/s, want at least 8", wire*8/1e6)
	}
	// Two equal bulk flows on one path: neither may starve (before the
	// allotments: 9.10 against 0.56 Mbit/s).
	low, high := min(r.perFlowOut[0], r.perFlowOut[1]), max(r.perFlowOut[0], r.perFlowOut[1])
	if low < 0.6*high {
		t.Errorf("flows %.2f and %.2f Mbit/s, want the smaller at least 60 %% of the larger", low*8/1e6, high*8/1e6)
	}
}

func TestAllocate(t *testing.T) {
	near := func(a, b float64) bool { return math.Abs(a-b) < 1e-6 }
	for _, c := range []struct {
		name     string
		capacity float64
		demands  []float64
		weights  []float64
		want     []float64
	}{
		{"one takes all", 50, []float64{3}, []float64{1}, []float64{50}},
		{"equal", 50, []float64{100, 100}, []float64{1, 1}, []float64{25, 25}},
		{"small demand kept, rest to the others", 50, []float64{2, 100, 100}, []float64{1, 1, 1}, []float64{2, 24, 24}},
		{"loss weights the contended part", 50, []float64{100, 100}, []float64{1, 0.75}, []float64{50 / 1.75, 50 * 0.75 / 1.75}},
		{"spare spread by demand", 50, []float64{10, 30}, []float64{1, 1}, []float64{12.5, 37.5}},
	} {
		got := allocate(c.capacity, c.demands, c.weights)
		for i := range got {
			if !near(got[i], c.want[i]) {
				t.Errorf("%s: %v, want %v", c.name, got, c.want)
				break
			}
		}
	}
}

func TestShareJoinAndIdle(t *testing.T) {
	l := NewRateLimiter(1_000_000)
	a, b := &limiterShare{}, &limiterShare{}
	now := simEpoch
	// a sends at the full rate for a while.
	for i := range 200 {
		l.consume(a, now.Add(time.Duration(i)*time.Millisecond), 1000)
	}
	now = now.Add(200 * time.Millisecond)
	l.consume(b, now, 1000)
	if a.allot.Load() >= 1_000_000 || b.allot.Load() == 0 {
		t.Fatalf("a joiner must get an allotment at once: a %d b %d", a.allot.Load(), b.allot.Load())
	}
	// b goes quiet; a keeps sending past shareIdle: b drops out, a gets all.
	for i := range 1200 {
		l.consume(a, now.Add(time.Duration(i+1)*time.Millisecond), 1000)
	}
	if len(l.shares) != 1 || a.allot.Load() != 1_000_000 {
		t.Fatalf("after b's idle time: %d shares, a's allotment %d", len(l.shares), a.allot.Load())
	}
}

// Repairs go at once and are paid for before more data goes, so that both
// together keep to the cap; allotments leave them room.
func TestRateLimiterRepairs(t *testing.T) {
	const rate, size = 1_000_000, 1000
	l := NewRateLimiter(rate)
	share := &limiterShare{}
	data, repairs, unpaid := 0, 0, 0
	for i := range 20_000 { // 0.1 ms each
		now := simEpoch.Add(time.Duration(i) * 100 * time.Microsecond)
		if !l.available(now, size) {
			continue
		}
		l.consume(share, now, size)
		data++
		if unpaid++; unpaid == 64 {
			unpaid = 0
			for range 32 {
				l.repairAt(now, size)
				repairs++
			}
		}
	}
	total := (data + repairs) * size
	if total < 2*rate*95/100 || total > 2*rate*105/100 {
		t.Fatalf("%d bytes in 2 s under a cap of %d a second", total, rate)
	}
	if allot := share.allot.Load(); allot < rate*55/100 || allot > rate*75/100 {
		t.Fatalf("allotment %d of %d with a third of the bytes repairs", allot, rate)
	}
	(*RateLimiter)(nil).Repair(size) // no cap
}

func TestRateLimiterDatagramOverhead(t *testing.T) {
	for _, overhead := range []uint64{0, 8, 20, 28, 36, 56} {
		l := NewRateLimiter(1_000_000)
		b := NewSender(simPacketSize, Options{Limiter: l, DatagramOverhead: overhead}).(*bbrSender)
		b.SetRTTStatsProvider(&simRTT{smoothed: time.Millisecond})
		b.onPacketSentUT(simEpoch, 1, 50)
		if got := l.burst - uint64(l.tokens); got != 50+overhead+28 {
			t.Fatalf("overhead %d: charged %d", overhead, got)
		}
		l.tokens = float64(simPacketSize + wireOverhead)
		if b.hasLimiterBudgetUT(simEpoch) != (overhead == 0) {
			t.Fatal("incorrect wire budget")
		}
	}
}

func TestRateLimiter(t *testing.T) {
	if NewRateLimiter(0) != nil {
		t.Fatal("0 must mean no limiter")
	}
	l := NewRateLimiter(1_000_000) // 1 MB/s, burst = 10 packets
	start := simEpoch
	if !l.available(start, 1500) {
		t.Fatal("a fresh bucket must allow a packet")
	}
	for range 20 {
		l.consume(nil, start, 1500)
	}
	if l.available(start, 1500) {
		t.Fatal("an empty bucket must refuse")
	}
	next := l.timeUntil(1500)
	if !next.After(start) {
		t.Fatalf("timeUntil %v not after %v", next, start)
	}
	if !l.available(start.Add(100*time.Millisecond), 1500) {
		t.Fatal("100 ms refills 100 kB")
	}
}

func TestHachimiKneeCeiling(t *testing.T) {
	b := NewSender(simPacketSize, Options{}).(*bbrSender)
	b.maxBandwidth.Reset(Bandwidth(mbps(20))*BytesPerSecond, 0)
	b.h.knee[phaseProbe] = lossAccount{acked: 80, lost: 20}
	b.h.knee[phaseCruise] = lossAccount{acked: 990, lost: 10}
	b.evaluateKneeUT()
	if b.h.ceiling == 0 {
		t.Fatal("20 % probe loss against 1 % cruise loss must set a ceiling")
	}
	if b.h.skipLeft == 0 {
		t.Fatal("a knee must back off probing")
	}
	b.h.skipLeft = 0
	b.h.knee[phaseProbe] = lossAccount{acked: 99, lost: 1}
	b.h.knee[phaseCruise] = lossAccount{acked: 990, lost: 10}
	b.evaluateKneeUT()
	if b.h.ceiling != 0 || b.h.backoff != 0 {
		t.Fatalf("a clean probe must lift the ceiling: ceiling %d backoff %d", b.h.ceiling, b.h.backoff)
	}
	b.h.knee[phaseProbe] = lossAccount{acked: 90, lost: 10}
	b.h.knee[phaseCruise] = lossAccount{acked: 900, lost: 100}
	b.evaluateKneeUT()
	if b.h.ceiling != 0 {
		t.Fatal("equal loss in both phases is the path's, not a knee")
	}
}

func TestBrakeIsBounded(t *testing.T) {
	estimate := Bandwidth(mbps(40)) * BytesPerSecond
	for _, c := range []struct{ delivered, want float64 }{
		{0.05, 0.85}, // one bad round takes at most 15 %
		{0.95, 0.95},
	} {
		b := NewSender(simPacketSize, Options{}).(*bbrSender)
		b.maxBandwidth.Reset(estimate, 0)
		b.brakeUT(simEpoch, Bandwidth(c.delivered*float64(estimate)))
		if got := float64(b.bandwidthEstimate()) / float64(estimate); math.Abs(got-c.want) > 0.001 {
			t.Errorf("a round that delivered %.2f of the estimate left %.3f, want %.2f", c.delivered, got, c.want)
		}
	}
}

func TestBrakeThreshold(t *testing.T) {
	ms := time.Millisecond
	for _, c := range []struct {
		options Options
		minRtt  time.Duration
		want    time.Duration
	}{
		{Options{}, 20 * ms, 30 * ms},   // floor 10 ms
		{Options{}, 240 * ms, 264 * ms}, // a tenth
		{Options{}, 400 * ms, 430 * ms}, // queue_target 30 ms
		{Options{QueueTarget: 5 * ms}, 240 * ms, 245 * ms},
		{Options{QueueTarget: 60 * ms}, 400 * ms, 440 * ms},
		{Options{QueueTarget: 60 * ms, Tuning: Tuning{BrakeQueueShare: 0.2}}, 400 * ms, 460 * ms},
		{Options{Tuning: Tuning{BrakeQueueMin: 20 * ms}}, 50 * ms, 70 * ms},
	} {
		if got := c.options.params().brakeThreshold(c.minRtt); got != c.want {
			t.Errorf("%+v at min_rtt %v: threshold %v, want %v", c.options, c.minRtt, got, c.want)
		}
	}
}

func TestTuningSwitches(t *testing.T) {
	b := NewSender(simPacketSize, Options{Tuning: Tuning{DisableKnee: true, CwndGain: 2}}).(*bbrSender)
	if b.congestionWindowGainConstant != 2 {
		t.Fatalf("cwnd gain %v, want 2", b.congestionWindowGainConstant)
	}
	b.maxBandwidth.Reset(Bandwidth(mbps(20))*BytesPerSecond, 0)
	b.h.knee[phaseProbe] = lossAccount{acked: 80, lost: 20}
	b.h.knee[phaseCruise] = lossAccount{acked: 990, lost: 10}
	b.evaluateKneeUT()
	if b.h.ceiling != 0 {
		t.Fatal("knee detection is off: no ceiling")
	}
	b = NewSender(simPacketSize, Options{Tuning: Tuning{DisableLossCompensation: true}}).(*bbrSender)
	for pn := congestion.PacketNumber(1); pn <= 100; pn++ {
		*b.h.phaseSlot(pn) = phaseDrain
		b.countOutcomeUT(pn, pn%5 == 0)
	}
	if b.h.lossRate != 0 {
		t.Fatalf("loss compensation is off: loss rate %v, want 0", b.h.lossRate)
	}
}
