package hachimi

// The connection trace, with hachimi_trace. Both ends sample each connection
// every connSampleEvery and log, as key=value,
//
//	trace: c=1a2b3c4d role=up …     what the last 5 s added, aligned to the clock
//	trace: detail c=… why=rx_loss … the 10 s around a burst of loss, a rise of the
//	                                RTT or a stall, one value for each sample
//	event: open | fail | close      see event_ut.go
//
// c names the connection. The two of a split pair share it, on both ends; role
// tells them apart. Without a split it is this end's own, and role is both.
// tx and rx are always seen from the end that logs.

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/sagernet/quic-go"
	quicCongestion "github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
)

const (
	traceInterval  = 5 * time.Second
	traceMinBytes  = 32 << 10  // less is not worth a line
	traceBusyBytes = 256 << 10 // after this much, quiet intervals are news
	traceTail      = 3

	detailSteps   = 20 // 10 s
	detailAfter   = 8  // of which so many after the trigger
	detailEvery   = 30 * time.Second
	detailLoss    = 0.1
	detailPackets = 100
	detailRTT     = 50 * time.Millisecond // above the minimum, at least

	traceClock = "15:04:05.0"
)

// traceLabel is what every line of a connection carries. split is the header
// (split_ut.go), or empty.
func traceLabel(split string) string {
	direction, id, _ := strings.Cut(split, " ")
	role := map[string]string{splitUpload: "up", splitDownload: "down"}[direction]
	if role == "" || len(id) < 8 {
		var random [4]byte
		_, _ = rand.Read(random[:])
		role, id = "both", hex.EncodeToString(random[:])
	}
	return "c=" + id[:8] + " role=" + role
}

// traceCounters are a connection's totals.
type traceCounters struct {
	quic         quic.ConnectionStats
	path         *FECStats // nil without FEC
	tx, rx       fecTally
	txUDP, rxUDP fecByteSample
	writeErrors  uint64
	sender       quicCongestion.CongestionControlEx
	limits       congestion.Limits
	givenUp      uint64 // packets lost, as the sender was told
}

func readTrace(stats quic.ConnectionStats, path *FECStats, sender quicCongestion.CongestionControlEx) traceCounters {
	c := traceCounters{quic: stats, path: path, sender: sender}
	if path != nil {
		if t := path.peer.Load(); t != nil {
			c.tx = *t
		}
		if t := path.received.Load(); t != nil {
			c.rx = *t
		}
		c.txUDP, c.rxUDP, c.writeErrors = path.tx.sample(), path.rx.sample(), path.writeErrors.Load()
	}
	if sender != nil {
		c.limits = congestion.LimitsOf(sender)
		if state, ok := congestion.StateOf(sender); ok {
			c.givenUp = state.LostPackets
		}
	}
	return c
}

// traceStep is what an interval added to them.
type traceStep struct {
	at       time.Time // its end
	interval time.Duration

	txBytes, rxBytes, sent, received, lost uint64 // QUIC; lost: after FEC
	givenUp                                uint64 // lost, before QUIC learned that some only came late

	tx, rx       fecTally // as its receiver counted; tx comes with the peer's tally, every 2 s
	txUDP, rxUDP fecByteSample
	writeErrors  uint64
	limits       congestion.Limits

	minRTT, rtt time.Duration
	pacing      congestion.Bandwidth
}

func (c *traceCounters) since(old *traceCounters, at time.Time, interval time.Duration) traceStep {
	step := traceStep{
		at: at, interval: interval,
		txBytes:  saturatingSub(c.quic.BytesSent, old.quic.BytesSent),
		rxBytes:  saturatingSub(c.quic.BytesReceived, old.quic.BytesReceived),
		sent:     saturatingSub(c.quic.PacketsSent, old.quic.PacketsSent),
		received: saturatingSub(c.quic.PacketsReceived, old.quic.PacketsReceived),
		// Can go down: a packet given up may still be acknowledged.
		lost:   saturatingSub(c.quic.PacketsLost, old.quic.PacketsLost),
		minRTT: c.quic.MinRTT, rtt: c.quic.SmoothedRTT,
	}
	// A path has counters of its own: nothing to compare right after a switch.
	if c.path != nil && c.path == old.path {
		step.tx, step.rx = c.tx.since(old.tx), c.rx.since(old.rx)
		step.txUDP, step.rxUDP = c.txUDP.since(old.txUDP), c.rxUDP.since(old.rxUDP)
		step.writeErrors = saturatingSub(c.writeErrors, old.writeErrors)
	}
	step.limits = c.limits
	if c.sender == old.sender {
		step.limits = c.limits.Since(old.limits)
		step.givenUp = saturatingSub(c.givenUp, old.givenUp)
	}
	return step
}

func (s *traceStep) add(next traceStep) {
	s.at, s.interval = next.at, s.interval+next.interval
	s.txBytes += next.txBytes
	s.rxBytes += next.rxBytes
	s.sent += next.sent
	s.received += next.received
	s.lost += next.lost
	s.givenUp += next.givenUp
	s.tx, s.rx = s.tx.plus(next.tx), s.rx.plus(next.rx)
	s.txUDP, s.rxUDP = s.txUDP.plus(next.txUDP), s.rxUDP.plus(next.rxUDP)
	s.writeErrors += next.writeErrors
	s.limits = s.limits.Plus(next.limits)
	s.minRTT, s.rtt, s.pacing = next.minRTT, next.rtt, next.pacing
}

// txLoss is what was lost on the way there: with FEC by the peer's count,
// before the repair, else by QUIC's.
func (s *traceStep) txLoss() (lost, total uint64) {
	if s.tx != (fecTally{}) {
		return uint64(s.tx.lost), uint64(s.tx.lost) + uint64(s.tx.arrived)
	}
	if s.txUDP != (fecByteSample{}) {
		return 0, 0 // the peer's count is to come
	}
	return min(s.lost, s.sent), s.sent
}

// rxLoss is what was lost on the way here; only FEC tells.
func (s *traceStep) rxLoss() (lost, total uint64) {
	return uint64(s.rx.lost), uint64(s.rx.lost) + uint64(s.rx.arrived)
}

func mbit(bytes uint64, interval time.Duration) string {
	if interval <= 0 {
		return "0"
	}
	return fmt.Sprintf("%.1f", float64(bytes)*8/interval.Seconds()/1e6)
}

func (s *traceStep) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "win=%.1f tx=%s rx=%s sent=%d recv=%d", s.interval.Seconds(), mbit(s.txBytes, s.interval), mbit(s.rxBytes, s.interval), s.sent, s.received)
	if s.lost > 0 {
		fmt.Fprintf(&b, " lost=%d", s.lost)
	}
	if s.givenUp > s.lost {
		fmt.Fprintf(&b, " late=%d", s.givenUp-s.lost)
	}
	for _, way := range []struct {
		name  string
		tally fecTally
		udp   fecByteSample
	}{{"tx", s.tx, s.txUDP}, {"rx", s.rx, s.rxUDP}} {
		t := way.tally
		if t.arrived > 0 || t.lost > 0 {
			fmt.Fprintf(&b, " %s_net=%d/%d/%d", way.name, t.arrived, t.lost, t.rebuilt)
		}
		if t.lost > 0 {
			fmt.Fprintf(&b, " %s_runs=%d/%d/%d/%d/%d/%d", way.name, t.runs[0], t.runs[1], t.runs[2], t.runs[3], t.runs[4], t.runs[5])
		}
		if t.bare > 0 || t.shortMissing > 0 {
			fmt.Fprintf(&b, " %s_miss=%d/%d", way.name, t.bare, t.shortMissing)
		}
		if t.late > 0 {
			fmt.Fprintf(&b, " %s_late=%d", way.name, t.late)
		}
		if way.udp != (fecByteSample{}) {
			fmt.Fprintf(&b, " %s_kib=%d/%d/%d", way.name, way.udp.source>>10, way.udp.repair>>10, (way.udp.plain+way.udp.tally)>>10)
		}
	}
	if s.writeErrors > 0 {
		fmt.Fprintf(&b, " write_errors=%d", s.writeErrors)
	}
	fmt.Fprintf(&b, " rtt=%d rtt_min=%d", s.rtt.Milliseconds(), s.minRTT.Milliseconds())
	return b.String()
}

func limitShares(limits congestion.Limits) string {
	total := limits.Total()
	if total <= 0 {
		return ""
	}
	var shares []string
	for reason, spent := range limits {
		if share := (100*spent + total/2) / total; share > 0 {
			shares = append(shares, fmt.Sprintf("%s:%d", congestion.LimitNames[reason], share))
		}
	}
	return " limit=" + strings.Join(shares, ",")
}

func senderFields(state congestion.State, at time.Time) string {
	rate := func(b congestion.Bandwidth) float64 { return float64(b) / 1e6 }
	line := fmt.Sprintf(" mode=%s bw=%.1f pacing=%.1f cwnd=%d inflight=%d", state.Mode, rate(state.Bandwidth), rate(state.PacingRate), state.Window>>10, state.InFlight>>10)
	if state.Ceiling > 0 {
		line += fmt.Sprintf(" ceiling=%.1f", rate(state.Ceiling))
	}
	if state.SelfCap > 0 {
		line += fmt.Sprintf(" selfcap=%.1f", rate(state.SelfCap))
	}
	if state.Backoff > 0 {
		line += fmt.Sprintf(" backoff=%d", state.Backoff)
	}
	if state.Loss > 0 {
		line += fmt.Sprintf(" loss=%.1f", 100*state.Loss)
	}
	if state.QueueKnown {
		line += fmt.Sprintf(" queue=%d", state.Queue.Milliseconds())
	}
	// Neither sent nor heard anything since.
	if age := at.Sub(state.At); age >= time.Second {
		line += fmt.Sprintf(" state_age=%.1f", age.Seconds())
	}
	return line
}

// tracer turns the steps of one connection into lines.
type tracer struct {
	window traceStep
	tail   int
	worst  struct {
		share       float64
		lost, total uint64
		way         string
		at          time.Time
	}

	steps []traceStep // the last detailSteps

	why      string // of a detail to come
	whyAt    time.Time
	left     int // steps until then
	detailed time.Time
}

// add takes the next step; stalled says that a stall was logged during it.
func (t *tracer) add(step traceStep, state *congestion.State, stalled bool) (lines []string) {
	if state != nil {
		step.pacing = state.PacingRate
	}
	t.window.add(step)
	if len(t.steps) == detailSteps {
		copy(t.steps, t.steps[1:])
		t.steps = t.steps[:detailSteps-1]
	}
	t.steps = append(t.steps, step)

	why, whyAt := t.judge(stalled)
	if why != "" && t.why == "" && (t.detailed.IsZero() || step.at.Sub(t.detailed) >= detailEvery) {
		t.why, t.whyAt, t.left = why, whyAt, detailAfter
	} else if t.why != "" {
		if t.left--; t.left <= 0 {
			lines = append(lines, t.detail())
		}
	}
	began := step.at.Add(-step.interval)
	if step.at.Unix()/int64(traceInterval/time.Second) != began.Unix()/int64(traceInterval/time.Second) {
		if line := t.close(state); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// judge looks at the last second.
func (t *tracer) judge(stalled bool) (why string, at time.Time) {
	var second traceStep
	for _, step := range t.steps[max(0, len(t.steps)-2):] {
		second.add(step)
	}
	at = second.at.Add(-second.interval)
	if stalled {
		why = "stall"
	}
	if second.received >= 20 && second.rtt > 2*second.minRTT && second.rtt-second.minRTT >= detailRTT {
		why = "rtt"
	}
	for _, way := range []struct {
		name string
		loss func() (lost, total uint64)
	}{{"tx", second.txLoss}, {"rx", second.rxLoss}} {
		lost, total := way.loss()
		if total < 20 || lost == 0 {
			continue
		}
		share := float64(lost) / float64(total)
		if share > t.worst.share {
			t.worst.share, t.worst.lost, t.worst.total, t.worst.way, t.worst.at = share, lost, total, way.name, at
		}
		if total >= detailPackets && share >= detailLoss {
			why = way.name + "_loss"
		}
	}
	return why, at
}

// close ends the window. A quiet one gives no line, unless it follows a busy
// one or a write failed.
func (t *tracer) close(state *congestion.State) string {
	window, worst := t.window, t.worst
	t.window = traceStep{}
	t.worst.share = 0
	bytes := max(window.txBytes, window.rxBytes)
	switch {
	case bytes >= traceBusyBytes:
		t.tail = traceTail
	case t.tail > 0:
		t.tail--
	case bytes < traceMinBytes && window.writeErrors == 0:
		return ""
	}
	line := window.String()
	if state != nil {
		line += senderFields(*state, window.at)
	}
	line += limitShares(window.limits)
	if worst.share > 0 {
		line += fmt.Sprintf(" worst=%s,%s,%.0f%%,%d/%d", worst.at.Format(traceClock), worst.way, 100*worst.share, worst.lost, worst.total)
	}
	return line
}

// finish gives what is left when the connection ends.
func (t *tracer) finish(state *congestion.State) (lines []string) {
	if t.why != "" {
		lines = append(lines, t.detail())
	}
	t.tail = 0
	if line := t.close(state); line != "" {
		lines = append(lines, line)
	}
	return lines
}

func (t *tracer) detail() string {
	steps := t.steps
	first := steps[0].at.Add(-steps[0].interval)
	line := fmt.Sprintf("detail why=%s at=%s from=%s step=%.1f", t.why, t.whyAt.Format(traceClock), first.Format(traceClock), connSampleEvery.Seconds())
	t.why, t.detailed = "", steps[len(steps)-1].at
	column := func(name string, value func(*traceStep) string) {
		values := make([]string, len(steps))
		empty := true
		for i := range steps {
			values[i] = value(&steps[i])
			empty = empty && values[i] == ""
		}
		if !empty {
			line += " " + name + "=" + strings.Join(values, ",")
		}
	}
	loss := func(count func(*traceStep) (lost, total uint64)) func(*traceStep) string {
		return func(step *traceStep) string {
			lost, total := count(step)
			if total == 0 {
				return ""
			}
			return fmt.Sprintf("%d/%d", lost, total)
		}
	}
	column("tx", func(step *traceStep) string { return mbit(step.txBytes, step.interval) })
	column("rx", func(step *traceStep) string { return mbit(step.rxBytes, step.interval) })
	column("tx_lost", loss((*traceStep).txLoss))
	column("rx_lost", loss((*traceStep).rxLoss))
	column("rtt", func(step *traceStep) string { return fmt.Sprint(step.rtt.Milliseconds()) })
	column("pacing", func(step *traceStep) string { return fmt.Sprintf("%.0f", float64(step.pacing)/1e6) })
	column("limit", func(step *traceStep) string {
		reason, longest := "", time.Duration(0)
		for i, spent := range step.limits {
			if spent > longest {
				reason, longest = congestion.LimitNames[i][:1], spent
			}
		}
		return reason
	})
	return line
}
