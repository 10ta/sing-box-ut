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
// an optional policer, a FIFO queue with a byte limit, propagation delay and
// optional ACK aggregation. Each case logs plain BBR (standard profile, no
// hachimi hooks) next to hachimi, so a failure shows how far off it is.

const simPacketSize = congestion.ByteCount(1200)

type simPath struct {
	rate        float64 // bottleneck, bytes per second
	buffer      float64 // queue limit, bytes
	oneWay      time.Duration
	loss        float64 // random loss before the bottleneck
	policerRate float64 // bytes per second, 0 = none
	policerSize float64 // bucket depth, bytes
	ackEvery    time.Duration
}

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
}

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

func (s *simulator) trySend(index int) {
	f := s.flows[index]
	for {
		if !f.cc.CanSend(f.inFlight) {
			return // the next ACK calls again
		}
		now := s.mono(s.now)
		if !f.cc.HasPacingBudget(now) {
			if f.sendPending {
				return
			}
			next := f.cc.TimeUntilSend(f.inFlight)
			at := time.Duration(next - simEpoch)
			if next.IsZero() || at <= s.now {
				at = s.now + congestion.MinPacingDelay
			}
			f.sendPending = true
			s.schedule(&simEvent{at: at, kind: simSend, flow: index})
			return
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
	if s.random.Float64() < s.path.loss {
		drop()
		return
	}
	size := float64(simPacketSize)
	if s.path.policerRate > 0 {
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
	s.schedule(&simEvent{at: s.queueEnd + s.path.oneWay, kind: simArrive, flow: flow, pn: pn})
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
			s.trySend(index)
		}
	}
	s.schedule(&simEvent{at: s.now + simTickEvery, kind: simTick})
}

func runSim(path simPath, duration time.Duration, makeCC []func() congestion.CongestionControlEx) simResult {
	s := &simulator{
		path:     path,
		random:   rand.New(rand.NewSource(1)),
		warmup:   duration / 4,
		lateFrom: duration * 2 / 3,
		tokens:   path.policerSize,
	}
	for _, newCC := range makeCC {
		f := &simFlow{cc: newCC(), outstanding: make(map[congestion.PacketNumber]simSent)}
		f.cc.SetRTTStatsProvider(&f.rtt)
		s.flows = append(s.flows, f)
	}
	for i := range s.flows {
		s.trySend(i)
	}
	s.schedule(&simEvent{at: simTickEvery, kind: simTick})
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
	b.h.knee[phaseProbe] = phaseCounter{acked: 80, lost: 20}
	b.h.knee[phaseCruise] = phaseCounter{acked: 990, lost: 10}
	b.evaluateKneeUT()
	if b.h.ceiling == 0 {
		t.Fatal("20 % probe loss against 1 % cruise loss must set a ceiling")
	}
	if b.h.skipLeft == 0 {
		t.Fatal("a knee must back off probing")
	}
	b.h.skipLeft = 0
	b.h.knee[phaseProbe] = phaseCounter{acked: 99, lost: 1}
	b.h.knee[phaseCruise] = phaseCounter{acked: 990, lost: 10}
	b.evaluateKneeUT()
	if b.h.ceiling != 0 || b.h.backoff != 0 {
		t.Fatalf("a clean probe must lift the ceiling: ceiling %d backoff %d", b.h.ceiling, b.h.backoff)
	}
	b.h.knee[phaseProbe] = phaseCounter{acked: 90, lost: 10}
	b.h.knee[phaseCruise] = phaseCounter{acked: 900, lost: 100}
	b.evaluateKneeUT()
	if b.h.ceiling != 0 {
		t.Fatal("equal loss in both phases is the path's, not a knee")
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
	b.h.knee[phaseProbe] = phaseCounter{acked: 80, lost: 20}
	b.h.knee[phaseCruise] = phaseCounter{acked: 990, lost: 10}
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
