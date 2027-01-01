package hachimi

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
)

// What a new connection costs the first megabyte of a client that has just
// downloaded at full speed, and in which of its stages. FEC on both ends, path
// selection on the client, three ports for the handshake.
//
//	cold          a new client
//	warm          the same connection, right after the download before
//	warm idle     the same connection, as long after it as a reconnect
//	again         the same client, a new connection
//	again blank   the same, with the loss figures of the last one forgotten
//
// HACHIMI_METER=1, without -race. HACHIMI_RECONNECT picks a link,
// HACHIMI_LEDGER_ROUNDS the samples per row (20).

type reconnectLink struct {
	name  string
	mbps  float64
	delay time.Duration // one way
	loss  float64       // of what the server sends
	cap   uint64        // max_mbps of the server
	room  time.Duration // queue before the bottleneck
}

var reconnectLinks = []reconnectLink{
	{"300", 300, 30 * time.Millisecond, 0, 1000, reconnectRoom},
	{"50", 50, 50 * time.Millisecond, 0, 50, reconnectRoom},
	{"50-loss13", 50, 50 * time.Millisecond, 0.13, 50, reconnectRoom},
	{"80-loss16", 80, 75 * time.Millisecond, 0.16, 200, reconnectRoom},
}

var reconnectSizes = []int{100<<10 + 1, 1 << 20} // one byte more than the mark at 100 KiB

const (
	reconnectGap   = time.Second
	reconnectRoom  = 50 * time.Millisecond
	reconnectTrips = 8 // round trips of the sender to report
)

// reconnectSample has times since the request was made.
type reconnectSample struct {
	ready time.Duration // the connection may be used
	first time.Duration // byte of the content
	k100  time.Duration
	done  time.Duration

	limits   congestion.Limits // what the server waited for
	sent     []uint64          // on the wire by so many round trips after ready
	memory   float64           // loss of the downlink known beforehand, -1: none
	resumed  bool              // the TLS session
	full     uint64            // dropped by the bottleneck
	deepest  time.Duration     // its longest queue
	window   ledgerState
	balanced bool
}

type reconnectBench struct {
	*ledger
	t    *testing.T
	ctx  context.Context
	link reconnectLink
}

func (r *ledgerRelay) set(mbps, loss float64, room time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rate, r.loss, r.room = mbps*1e6/8, loss, room
}

func (r *ledgerRelay) watch(on bool) (flight []ledgerFlight, full uint64, deepest time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	flight, full, deepest = r.flight, r.full, r.deepest
	r.flight, r.full, r.deepest, r.watching = nil, 0, 0, on
	return flight, full, deepest
}

func (c *Client) currentForTest() *clientQUICConnection {
	c.connAccess.Lock()
	defer c.connAccess.Unlock()
	return c.conn
}

// preheat downloads at full speed for about two seconds.
func (b *reconnectBench) preheat(client *Client) error {
	size := int(b.link.mbps * 1e6 / 8 * 2)
	c, err := client.DialConn(b.ctx, M.ParseSocksaddr("size.test:80"))
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err = c.Write(binary.BigEndian.AppendUint32(nil, uint32(size))); err != nil {
		return err
	}
	_, err = io.CopyN(io.Discard, c, int64(size))
	return err
}

// hangUp ends the connection of a client that goes on.
func (b *reconnectBench) hangUp(client *Client) error {
	old := client.currentForTest()
	client.CloseIdleConnections()
	if old == nil || old.active() {
		return E.New("the connection did not end")
	}
	return nil
}

func (b *reconnectBench) fetch(client *Client, main ledgerMain, size int, before ledgerState) (s reconnectSample, err error) {
	limits := func() congestion.Limits {
		if w := b.watch.Load(); w != nil {
			if sender := w.sender.Load(); sender != nil {
				return congestion.LimitsOf(sender.cc)
			}
		}
		return congestion.Limits{}
	}
	s.memory = -1
	if v := client.fecMemory.down.Load(); v != 0 {
		s.memory, _ = unpackLoss(v)
	}
	watch, spent := b.watch.Load(), limits()
	b.relay.watch(true)
	defer b.relay.watch(false)
	start := time.Now()
	conn, err := client.offer(b.ctx)
	if err != nil {
		return s, err
	}
	s.ready = time.Since(start)
	c, err := client.DialConn(b.ctx, M.ParseSocksaddr("size.test:80"))
	if err != nil {
		return s, err
	}
	defer c.Close()
	if c.(*clientConn).parent != conn {
		return s, E.New("the request took another connection")
	}
	c.SetDeadline(start.Add(20 * time.Second))
	got := make([]byte, size)
	if _, err = c.Write(binary.BigEndian.AppendUint32(nil, uint32(size))); err != nil {
		return s, err
	}
	for _, part := range []struct {
		from, to int
		at       *time.Duration
	}{{0, 1, &s.first}, {1, 100 << 10, &s.k100}, {100 << 10, size, &s.done}} {
		if _, err = io.ReadFull(c, got[part.from:part.to]); err != nil {
			return s, err
		}
		*part.at = time.Since(start)
	}
	s.limits = limits()
	if b.watch.Load() == watch {
		s.limits = s.limits.Since(spent)
	}
	var flight []ledgerFlight
	flight, s.full, s.deepest = b.relay.watch(false)
	s.sent = make([]uint64, reconnectTrips)
	for _, f := range flight {
		for i := range s.sent {
			if f.at.Before(start.Add(s.ready + time.Duration(i+1)*2*b.link.delay)) {
				s.sent[i] += uint64(f.bytes)
			}
		}
	}
	s.resumed = conn.quicConn.ConnectionState().TLS.DidResume
	c.Close()
	for i, v := range got {
		if v != fecPayloadByte(i) {
			return s, fmt.Errorf("byte %d corrupted", i)
		}
	}
	after := b.settle(client, main, 2*b.link.delay+100*time.Millisecond)
	s.balanced = after.balanced()
	s.window.conn, s.window.others = after.conn.since(before.conn), after.others.since(before.others)
	return s, nil
}

// one takes one sample of a kind, on a client of its own.
func (b *reconnectBench) one(kind string, size int, gap time.Duration) (s reconnectSample, err error) {
	b.watch.Store(nil)
	client, main := b.open(b.t, b.ctx)
	defer client.CloseWithError(io.EOF)
	if kind == "cold" {
		return b.fetch(client, main, size, ledgerState{})
	}
	if err = b.preheat(client); err != nil {
		return s, E.Cause(err, "preheat")
	}
	conn := client.currentForTest()
	if strings.HasPrefix(kind, "warm") {
		if kind == "warm idle" {
			time.Sleep(gap)
		}
		s, err = b.fetch(client, main, size, b.settle(client, main, 0))
		if err == nil && client.currentForTest() != conn {
			err = E.New("reconnected")
		}
		return s, err
	}
	if err = b.hangUp(client); err != nil {
		return s, err
	}
	if strings.HasSuffix(kind, "blank") {
		client.fecMemory.down.Store(0)
		client.fecMemory.up.Store(0)
	}
	time.Sleep(gap)
	if strings.HasPrefix(kind, "changed") { // the loss is not what it was
		loss := 0.13
		if b.link.loss > 0 {
			loss = 0
		}
		b.shape(loss)
		defer b.shape(b.link.loss)
	}
	main = ledgerMain{client, b.relay.next()}
	s, err = b.fetch(client, main, size, ledgerState{})
	if err == nil && client.currentForTest() == conn {
		err = E.New("not a new connection")
	}
	return s, err
}

func (b *reconnectBench) shape(loss float64) {
	b.relay.set(b.link.mbps, loss, b.link.room)
}

type reconnectRows map[string][]*reconnectSample // by round; nil: failed

func reconnectMedian(values []time.Duration) time.Duration { return ledgerRank(values, 50) }

func (b *reconnectBench) report(name string, size int, rows []*reconnectSample) {
	var ready, first, k100, done, wait, rest []time.Duration
	var limits congestion.Limits
	var conn, others ledgerPath
	var full uint64
	sent := make([][]time.Duration, reconnectTrips) // bytes, to share ledgerRank
	resumed, unbalanced, memory, known := 0, 0, 0.0, 0
	for _, s := range rows {
		if s == nil {
			continue
		}
		ready, first, k100, done = append(ready, s.ready), append(first, s.first), append(k100, s.k100), append(done, s.done)
		wait, rest = append(wait, s.first-s.ready), append(rest, s.done-s.first)
		limits = limits.Plus(s.limits)
		conn, others = conn.add(s.window.conn), others.add(s.window.others)
		full += s.full
		for i, v := range s.sent {
			sent[i] = append(sent[i], time.Duration(v)*time.Millisecond)
		}
		if s.resumed {
			resumed++
		}
		if !s.balanced {
			unbalanced++
		}
		if s.memory >= 0 {
			known++
			memory += s.memory
		}
	}
	n := len(done)
	if n == 0 {
		b.t.Errorf("%s %d: all of %d failed", name, size, len(rows))
		return
	}
	var curve []string
	for _, at := range sent {
		curve = append(curve, fmt.Sprint(int64(reconnectMedian(at)/time.Millisecond)>>10))
	}
	kib := func(v uint64) float64 { return float64(v) / float64(n) / 1024 }
	b.t.Logf("%s %d ok=%d/%d done %v (%v-%v, p95 %v) = ready %v + first %v + rest %v; 100K at %v; sent KiB by trip %s;%s",
		name, size>>10, n, len(rows), reconnectMedian(done), ledgerRank(done, 1), ledgerRank(done, 100), ledgerRank(done, 95),
		reconnectMedian(ready), reconnectMedian(wait), reconnectMedian(rest), reconnectMedian(k100), strings.Join(curve, "/"), limitShares(limits))
	b.t.Logf("%s %d IP KiB down %.0f up %.1f others %.1f, repairs %.0f, port drops %.1f; memory %d, mean %.1f%%; resumed %d, unbalanced %d",
		name, size>>10, kib(conn.down.ip()), kib(conn.up.ip()), kib(others.down.ip()+others.up.ip()), kib(conn.down.in[2]), float64(full)/float64(n),
		known, 100*memory/float64(max(known, 1)), resumed, unbalanced)
}

// compare pairs the samples of a round.
func (b *reconnectBench) compare(size int, a, over []*reconnectSample, title string) {
	var ready, first, rest, done []time.Duration
	for i := range a {
		if x, y := a[i], over[i]; x != nil && y != nil {
			ready = append(ready, x.ready-y.ready)
			first = append(first, x.first-x.ready-(y.first-y.ready))
			rest = append(rest, x.done-x.first-(y.done-y.first))
			done = append(done, x.done-y.done)
		}
	}
	if len(done) == 0 {
		return
	}
	b.t.Logf("%s %d: +%v (quartiles %v, %v; %d pairs): ready %v, first %v, rest %v", title, size>>10, reconnectMedian(done),
		ledgerRank(done, 25), ledgerRank(done, 75), len(done), reconnectMedian(ready), reconnectMedian(first), reconnectMedian(rest))
}

func TestReconnect(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 to measure reconnects")
	}
	only := os.Getenv("HACHIMI_RECONNECT")
	for _, link := range reconnectLinks {
		if only == "" || only == link.name {
			t.Run(link.name, func(t *testing.T) { testReconnect(t, link) })
		}
	}
}

func newReconnectBench(t *testing.T, ctx context.Context, link reconnectLink, sender congestion.Options) *reconnectBench {
	t.Helper()
	if sender.Limiter == nil {
		sender.Limiter = congestion.NewRateLimiter(link.cap * 1_000_000 / 8)
	}
	b := &reconnectBench{startLedgerWith(t, ctx, link.delay, link.loss, sender), t, ctx, link}
	b.options.HandshakePorts = 3
	b.shape(link.loss)
	return b
}

func testReconnect(t *testing.T, link reconnectLink) {
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Minute)
	defer cancel()
	b := newReconnectBench(t, ctx, link, congestion.Options{})
	rounds, drops := ledgerRounds(), ledgerDrops()
	order := rand.New(rand.NewSource(314))
	type job struct {
		kind string
		size int
		gap  time.Duration
		name string
	}
	plan := []job{}
	for _, size := range reconnectSizes {
		for _, kind := range []string{"cold", "warm", "again"} {
			plan = append(plan, job{kind, size, reconnectGap, kind})
		}
	}
	for _, kind := range []string{"warm idle", "again blank"} {
		plan = append(plan, job{kind, 1 << 20, reconnectGap, kind})
	}
	few := []job{{"changed", 1 << 20, reconnectGap, "changed"}, {"changed blank", 1 << 20, reconnectGap, "changed blank"}}
	rows := map[int]reconnectRows{}
	failed := 0
	run := func(jobs []job, rounds int) {
		for range rounds {
			for _, i := range order.Perm(len(jobs)) {
				j := jobs[i]
				s, err := b.one(j.kind, j.size, j.gap)
				kept := &s
				if err != nil {
					failed++
					kept = nil
					t.Logf("%s %d failed: %v", j.name, j.size, err)
				}
				if rows[j.size] == nil {
					rows[j.size] = reconnectRows{}
				}
				rows[j.size][j.name] = append(rows[j.size][j.name], kept)
			}
		}
	}
	run(plan, rounds)
	run(few, (rounds+1)/2)
	if link.name == reconnectLinks[0].name { // does it matter how long ago?
		run([]job{{"again", 1 << 20, 10 * time.Second, "again after 10s"}, {"again", 1 << 20, time.Minute, "again after 60s"}}, (rounds+4)/5)
	}
	for _, size := range reconnectSizes {
		r := rows[size]
		for _, name := range []string{"cold", "warm", "warm idle", "again", "again blank", "again after 10s", "again after 60s", "changed", "changed blank"} {
			if r[name] != nil {
				b.report(name, size, r[name])
			}
		}
		b.compare(size, r["again"], r["warm"], "again over warm")
		b.compare(size, r["cold"], r["again"], "cold over again")
		if r["again blank"] != nil {
			b.compare(size, r["warm idle"], r["warm"], "idle over warm")
			b.compare(size, r["again blank"], r["again"], "blank over again")
			b.compare(size, r["changed blank"], r["changed"], "changed: blank over again")
		}
	}
	t.Logf("switches %d; UDP buffer drops %s to %s", b.switches.Load(), drops, ledgerDrops())
	if failed > 0 {
		t.Errorf("%d samples failed", failed)
	}
	if n := b.switches.Load(); n > 0 {
		t.Errorf("%d switches between equal paths", n)
	}
}

// Ways for a new connection to find its speed sooner, and what they cost: the
// queue and the drops at the bottleneck, and a long download. Each way has a
// server of its own; the samples of a round follow one another.
var (
	startupWays = []struct {
		name   string
		tuning congestion.Tuning
	}{
		{"now", congestion.Tuning{StartupGain: 2.885, StartupCwndGain: 2.885}},
		{"speed", congestion.Tuning{StartupGain: 2.885, StartupCwndGain: 2.885, Resume: true}},
		{"speed+cap", congestion.Tuning{StartupGain: 2.885, StartupCwndGain: 2.885, Resume: true, SelfCap: true, SelfCapSure: 0.9}},
	}
	startupLinks = append([]reconnectLink{
		{"5-deep", 5, 50 * time.Millisecond, 0, 1000, 300 * time.Millisecond},
		{"50-shallow", 50, 50 * time.Millisecond, 0, 1000, 5 * time.Millisecond},
		{"50-loss13-nocap", 50, 50 * time.Millisecond, 0.13, 1000, reconnectRoom},
	}, reconnectLinks...)
)

func TestStartupWays(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 to compare ways to start")
	}
	only := os.Getenv("HACHIMI_RECONNECT")
	for _, link := range startupLinks {
		if only == "" || only == link.name {
			t.Run(link.name, func(t *testing.T) { testStartupWays(t, link) })
		}
	}
}

func testStartupWays(t *testing.T, link reconnectLink) {
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Minute)
	defer cancel()
	var benches []*reconnectBench
	for _, way := range startupWays {
		benches = append(benches, newReconnectBench(t, ctx, link, congestion.Options{Tuning: way.tuning}))
	}
	sizes := reconnectSizes
	if link.mbps > 10 {
		sizes = append(sizes[:len(sizes):len(sizes)], 8<<20)
	}
	// What a way remembers it has from a download of two seconds.
	heat := func(i int) {
		if startupWays[i].tuning.Resume {
			if _, err := benches[i].one("cold", max(1<<20, int(link.mbps*2e6/8)), 0); err != nil {
				t.Logf("%s: the download before: %v", startupWays[i].name, err)
			}
		}
	}
	for i := range benches {
		heat(i)
	}
	rounds, order, failed := ledgerRounds(), rand.New(rand.NewSource(314)), 0
	type stage struct {
		size int
		kind string
	}
	var stages []stage
	for _, size := range sizes { // the application was started anew
		stages = append(stages, stage{size, "cold"})
	}
	// Last, a path that has become five times slower since.
	stages = append(stages, stage{1 << 20, "again"}, stage{1 << 20, "slower"})
	for _, stage := range stages {
		size, kind := stage.size, stage.kind
		if kind == "again" {
			rounds = (rounds + 1) / 2
		}
		rows := make([][]*reconnectSample, len(benches))
		for range rounds {
			for _, i := range order.Perm(len(benches)) {
				of := kind
				if kind == "slower" {
					of = "cold"
					heat(i)
					benches[i].relay.set(link.mbps/5, link.loss, link.room)
				}
				s, err := benches[i].one(of, size, 0)
				if kind == "slower" {
					benches[i].shape(link.loss)
				}
				kept := &s
				if err != nil {
					failed++
					kept = nil
					t.Logf("%s %d failed: %v", startupWays[i].name, size, err)
				}
				rows[i] = append(rows[i], kept)
			}
		}
		for i, way := range startupWays {
			var done, gain, queue []time.Duration
			var drops, repairs, down uint64
			for round, s := range rows[i] {
				if s == nil {
					continue
				}
				done, queue = append(done, s.done), append(queue, s.deepest)
				drops, repairs, down = drops+s.full, repairs+s.window.conn.down.in[2], down+s.window.conn.down.ip()
				if base := rows[0][round]; base != nil {
					gain = append(gain, s.done-base.done)
				}
			}
			if n := uint64(len(done)); n > 0 && len(gain) > 0 {
				t.Logf("%s %dK %s: %v (p95 %v) against now %v (%v, %v); queue %v (most %v), drops %.1f, repairs %d KiB, down %d KiB; %d/%d",
					way.name, size>>10, kind, reconnectMedian(done), ledgerRank(done, 95), reconnectMedian(gain), ledgerRank(gain, 25), ledgerRank(gain, 75),
					reconnectMedian(queue), ledgerRank(queue, 100), float64(drops)/float64(n), repairs/n>>10, down/n>>10, n, rounds)
			}
		}
	}
	if failed > 0 {
		t.Errorf("%d samples failed", failed)
	}
}
