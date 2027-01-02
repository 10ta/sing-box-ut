package hachimi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// hachimi_trace is the only switch: without it a client keeps no watch, and
// everything that logs through one accepts that.
func TestTraceOff(t *testing.T) {
	t.Setenv("HACHIMI_TRACE", "1")
	watch := newConnWatch(log.NewNOPFactory().Logger(), nil, nil, false, "", nil, nil, nil)
	if watch != nil {
		t.Fatal("connection watched without hachimi_trace")
	}
	watch.setSender(nil)
	watch.tracePath(nil)
	watch.closing(io.EOF)
	watch.paired(time.Hour, "")
	if watch.beginDownloadTrace() != nil {
		t.Fatal("download traced without hachimi_trace")
	}
	target := watch.target(M.Socksaddr{})
	if target != nil {
		t.Fatal("target watched without hachimi_trace")
	}
	target.asked()
	target.connected()
	target.answered()
	target.closed()
	attempt := new(Client).newAttempt("")
	if attempt != nil {
		t.Fatal("attempt timed without hachimi_trace")
	}
	attempt.dialed(nil)
	attempt.opened(nil)
	attempt.failed("", io.EOF)
	if ctx := context.Background(); attempt.watch(ctx) != ctx {
		t.Fatal("request traced without hachimi_trace")
	}
}

func TestTraceLabel(t *testing.T) {
	id := strings.Repeat("0123456789abcdef", 2)
	if label := traceLabel("upload " + id); label != "c=01234567 role=up" {
		t.Fatal(label)
	}
	if label := traceLabel("download " + id); label != "c=01234567 role=down" {
		t.Fatal(label)
	}
	if label := traceLabel(""); !regexp.MustCompile(`^c=[0-9a-f]{8} role=both$`).MatchString(label) || label == traceLabel("") {
		t.Fatal(label)
	}
}

func TestTracer(t *testing.T) {
	var tr tracer
	at := time.Unix(1000, 0)
	next := func(step traceStep, stalled bool) []string {
		at = at.Add(connSampleEvery)
		step.at, step.interval = at, connSampleEvery
		return tr.add(step, nil, stalled)
	}
	window := func(step traceStep) (lines []string) {
		for range 10 {
			lines = append(lines, next(step, false)...)
		}
		return lines
	}
	one := func(lines []string, want ...string) {
		t.Helper()
		if len(lines) != 1 {
			t.Fatalf("%d lines: %q", len(lines), lines)
		}
		for _, w := range want {
			if !strings.Contains(lines[0], w) {
				t.Errorf("%q missing from %q", w, lines[0])
			}
		}
	}
	none := func(lines []string) {
		t.Helper()
		if len(lines) != 0 {
			t.Fatalf("logged %q", lines)
		}
	}

	none(window(traceStep{txBytes: 100}))
	one(window(traceStep{rxBytes: 4 << 10}), "win=5.0 tx=0.0 rx=0.1") // short downloads count
	none(window(traceStep{}))
	busy := traceStep{
		txBytes: 125_000, sent: 100, lost: 1, received: 30, minRTT: 120 * time.Millisecond, rtt: 150 * time.Millisecond,
		limits: congestion.Limits{congestion.LimitWindow: 400 * time.Millisecond, congestion.LimitPacing: 100 * time.Millisecond},
	}
	one(window(busy), "tx=2.0 rx=0.0 sent=1000 recv=300 lost=10", "rtt=150 rtt_min=120", "limit=window:80,pacing:20", "worst=", ",tx,1%,1/100")
	for range traceTail {
		one(window(traceStep{}), "tx=0.0 rx=0.0 sent=0 recv=0")
	}
	none(window(traceStep{}))
	one(window(traceStep{writeErrors: 1}), "write_errors=10")

	// Loss on the way here, seen in the second it happens.
	good, bad := traceStep{rx: fecTally{arrived: 200}}, traceStep{rx: fecTally{arrived: 140, lost: 60, runs: [6]uint32{30, 15}}}
	window(good)
	next(bad, false)
	began := at.Add(-2 * connSampleEvery)
	var lines []string
	for range detailAfter {
		lines = append(lines, next(good, false)...)
	}
	one(lines, "detail why=rx_loss at="+began.Format(traceClock), "step=0.5", "rx_lost=", ",60/200,0/200")
	if strings.Contains(lines[0], "tx_lost=") {
		t.Error("an empty column in ", lines[0])
	}
	if n := strings.Count(regexp.MustCompile(` rx=(\S+)`).FindString(lines[0]), ",") + 1; n != detailSteps {
		t.Errorf("%d values in %q", n, lines[0])
	}
	// Not again within detailEvery, and then for a stall.
	for range 20 {
		if slices.ContainsFunc(next(bad, true), func(line string) bool { return strings.HasPrefix(line, "detail") }) {
			t.Fatal("details in a row")
		}
	}
	for range 60 {
		next(traceStep{}, false)
	}
	next(traceStep{}, true)
	if lines = tr.finish(nil); len(lines) == 0 || !strings.Contains(lines[0], "detail why=stall") {
		t.Fatalf("not given at the end: %q", lines)
	}
}

func TestTraceSteps(t *testing.T) {
	a, b := new(FECStats), new(FECStats)
	at := time.Unix(1, 0)
	// PacketsLost can go down (late packets), and so can the peer's tally.
	old := traceCounters{quic: quic.ConnectionStats{PacketsLost: 9, BytesSent: 5}, path: a, rx: fecTally{arrived: 10, lost: 5}, tx: fecTally{arrived: 1000}}
	now := traceCounters{quic: quic.ConnectionStats{PacketsLost: 8, BytesSent: 7}, path: a, rx: fecTally{arrived: 30, lost: 6}, tx: fecTally{arrived: 3}}
	step := now.since(&old, at, time.Second)
	if step.lost != 0 || step.txBytes != 2 || step.rx.arrived != 20 || step.rx.lost != 1 || step.tx.arrived != 3 {
		t.Fatalf("%+v", step)
	}
	now.path = b // a switch
	if step = now.since(&old, at, time.Second); step.txBytes != 2 || step.rx != (fecTally{}) || step.tx != (fecTally{}) {
		t.Fatalf("compared the counters of two paths: %+v", step)
	}
}

func (l *testLogger) matching(pattern string) (found [][]string) {
	expression := regexp.MustCompile(pattern)
	l.access.Lock()
	defer l.access.Unlock()
	for _, line := range l.lines {
		if match := expression.FindStringSubmatch(line); match != nil {
			found = append(found, match)
		}
	}
	return found
}

func (l *testLogger) await(t *testing.T, pattern string, count int) [][]string {
	t.Helper()
	for range 100 {
		if found := l.matching(pattern); len(found) >= count {
			return found
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("not %d times in the log: %s", count, pattern)
	return nil
}

func tracedOptions(t *testing.T, ctx context.Context, mode testObfsMode, server M.Socksaddr, logs logger.Logger) ClientOptions {
	return ClientOptions{
		Context: ctx, Dialer: N.SystemDialer, Logger: logs, Trace: logs != nil, ServerAddress: server,
		MeowPassword: mode.meow, MeowFEC: mode.fec, Password: testPassword, TLSConfig: clientTLS(t, ctx),
	}
}

func startClient(t *testing.T, options ClientOptions) *Client {
	t.Helper()
	client, err := NewClient(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.CloseWithError(io.EOF) })
	return client
}

func TestClosedBy(t *testing.T) {
	remote, local := &quic.ApplicationError{Remote: true}, &quic.ApplicationError{}
	enough := errors.New("enough")
	for _, test := range []struct {
		name  string
		note  *closeNote
		cause error
		want  string
	}{
		{"no note", nil, remote, "peer"},
		{"own close", &closeNote{enough, true}, local, "local"},
		{"own close overtaken by the peer's", &closeNote{enough, true}, remote, "local"},
		{"noted after the peer's close", &closeNote{enough, false}, remote, "peer"},
		{"noted for the peer's close", &closeNote{fmt.Errorf("receive: %w", remote), true}, remote, "peer"},
		{"timeout", &closeNote{enough, true}, &quic.IdleTimeoutError{}, "timeout"},
	} {
		if got := test.note.by(test.cause); got != test.want {
			t.Errorf("%s: by=%s, want %s", test.name, got, test.want)
		}
	}
}

// Both ends name both connections of a pair alike, from the start to the end.
func TestEventsSplit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverLogs, clientLogs := newTestLogger(t), newTestLogger(t)
	server := startLoggedService(t, ctx, fecMode, echoHandler{}, nil, "127.0.0.1:0", 100, false, serverLogs, true)
	options := tracedOptions(t, ctx, fecMode, server, clientLogs)
	options.Download = &DownloadOptions{Dialer: N.SystemDialer, ServerAddress: server}
	client := startClient(t, options)
	if err := smallEcho(ctx, client); err != nil {
		t.Fatal(err)
	}
	names := func(found [][]string) (names []string) {
		for _, match := range found {
			names = append(names, match[1])
		}
		slices.Sort(names)
		return slices.Compact(names)
	}
	const label = `(c=[0-9a-f]{8} role=(?:up|down))`
	opened := names(clientLogs.await(t, `event: open `+label+` local=127\.0\.0\.1:\d+ peer=127\.0\.0\.1:\d+ quic=\d+\.\d+s auth=\d+\.\d+s$`, 2))
	if len(opened) != 2 || opened[0][:10] != opened[1][:10] {
		t.Fatal("a pair opened as ", opened)
	}
	if got := names(serverLogs.await(t, `event: open `+label+` peer=127\.0\.0\.1:\d+ auth=`, 2)); !slices.Equal(got, opened) {
		t.Fatalf("server %q, client %q", got, opened)
	}
	client.CloseWithError(errors.New("enough"))
	if got := names(clientLogs.await(t, `event: close `+label+` by=local life=\d+\.\ds sent=\d+ received=\d+ reason=`, 2)); !slices.Equal(got, opened) {
		t.Fatalf("client closed %q of %q", got, opened)
	}
	if len(clientLogs.matching(`event: close .*reason="enough"`)) != 1 {
		t.Error("the client does not say why")
	}
	if got := names(serverLogs.await(t, `event: close `+label+` by=(?:peer|local)`, 2)); !slices.Equal(got, opened) {
		t.Fatalf("server closed %q of %q", got, opened)
	}
	if len(serverLogs.matching(`event: close .* by=peer`)) == 0 {
		t.Error("the server does not say that the client closed")
	}
}

// A connection may end before its second sample: its lines have the FEC bytes
// from the start on, on both ends.
func TestTraceFromStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverLogs, clientLogs := newTestLogger(t), newTestLogger(t)
	server := startLoggedService(t, ctx, fecMode, sizeHandler{}, nil, "127.0.0.1:0", 100, false, serverLogs, true)
	client := startClient(t, tracedOptions(t, ctx, fecMode, server, clientLogs))
	const size = 100 << 10
	if _, err := fecDownload(ctx, client, size); err != nil {
		t.Fatal(err)
	}
	client.CloseWithError(io.EOF)
	for _, end := range []struct {
		logs  *testLogger
		field string
	}{{clientLogs, "rx_kib"}, {serverLogs, "tx_kib"}} {
		end.logs.await(t, `event: close `, 1) // after the last trace line
		kib := 0
		for _, line := range end.logs.matching(`trace: c=.* ` + end.field + `=(\d+)/(\d+)/(\d+)`) {
			for _, text := range line[1:] {
				n, _ := strconv.Atoi(text)
				kib += n
			}
		}
		// Where the clock splits the download, a small part gives no line.
		if kib < (size-traceMinBytes)>>10 {
			t.Errorf("%s adds up to %d KiB, the download alone is %d", end.field, kib, size>>10)
		}
	}
}

// shutConn has a handshake of its own that does not come about.
type shutConn struct{ net.Conn }

func (shutConn) Established() (time.Duration, bool) { return 0, false }

type shutDialer struct{ N.Dialer }

func (d shutDialer) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	conn, err := d.Dialer.DialContext(ctx, network, destination)
	return shutConn{conn}, err
}

type noDialer struct{ N.Dialer }

func (noDialer) DialContext(context.Context, string, M.Socksaddr) (net.Conn, error) {
	return nil, errors.New("no route")
}

func TestEventsFail(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	nobody := M.SocksaddrFromNet(silent.LocalAddr())
	serverLogs := newTestLogger(t)
	server := startLoggedService(t, ctx, fecMode, echoHandler{}, nil, "127.0.0.1:0", 100, false, serverLogs, true)
	for _, test := range []struct {
		stage, reason string
		change        func(*ClientOptions)
	}{
		{"dial", "no route", func(o *ClientOptions) { o.Dialer = noDialer{o.Dialer} }},
		{"outer", "", func(o *ClientOptions) { o.Dialer, o.ServerAddress = shutDialer{o.Dialer}, nobody }},
		{"quic", "", func(o *ClientOptions) { o.ServerAddress = nobody }},
		{"auth", "404", func(o *ClientOptions) { o.Password = "wrong" }},
	} {
		t.Run(test.stage, func(t *testing.T) {
			logs := newTestLogger(t)
			options := tracedOptions(t, ctx, fecMode, server, logs)
			options.TLSConfig.SetHandshakeTimeout(2 * time.Second)
			test.change(&options)
			client := startClient(t, options)
			if _, err := client.DialConn(ctx, M.ParseSocksaddr("echo.test:80")); err == nil {
				t.Fatal("connected")
			}
			found := logs.await(t, `event: fail c=[0-9a-f]{8} role=both peer=\S+ stage=(\w+) after=\d+\.\d\ds.* reason="(.*)"$`, 1)
			if len(found) != 1 || found[0][1] != test.stage || !strings.Contains(found[0][2], test.reason) {
				t.Fatalf("%q", found)
			}
			if len(logs.matching(`event: open`)) != 0 {
				t.Fatal("opened too")
			}
		})
	}
	serverLogs.await(t, `event: fail peer=127\.0\.0\.1:\d+ stage=auth reason="unknown password"`, 1)
}

// upLossConn drops a share of what arrives at the server while on.
type upLossConn struct {
	net.PacketConn
	on atomic.Bool
}

func (c *upLossConn) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		n, addr, err := c.PacketConn.ReadFrom(b)
		if err != nil || !c.on.Load() || rand.Float64() >= 0.3 {
			return n, addr, err
		}
	}
}

type sinkHandler struct{ echoHandler }

func (sinkHandler) NewConnectionEx(_ context.Context, conn net.Conn, _, _ M.Socksaddr, _ N.CloseHandlerFunc) {
	go func() {
		defer conn.Close()
		_, _ = io.Copy(io.Discard, conn)
	}()
}

// 30% lost on the way up for 5 s: the server says so, and when.
func TestTraceLoss(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lossy := new(upLossConn)
	serverLogs, clientLogs := newTestLogger(t), newTestLogger(t)
	server := startLoggedService(t, ctx, fecMode, sinkHandler{}, func(conn net.PacketConn) net.PacketConn {
		lossy.PacketConn = conn
		return lossy
	}, "127.0.0.1:0", 100, false, serverLogs, true)
	options := tracedOptions(t, ctx, fecMode, server, clientLogs)
	options.Congestion.Limiter = congestion.NewRateLimiter(20_000_000 / 8)
	client := startClient(t, options)
	conn, err := client.DialConn(ctx, M.ParseSocksaddr("sink.test:80"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(30 * time.Second))
	done := make(chan error, 1)
	stop := make(chan struct{})
	go func() {
		payload := make([]byte, 64<<10)
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if _, err := conn.Write(payload); err != nil {
				done <- err
				return
			}
		}
	}()
	time.Sleep(4 * time.Second)
	if found := serverLogs.matching(`why=\w+_loss`); len(found) != 0 {
		t.Fatalf("before the loss: %q", found)
	}
	lossy.on.Store(true)
	start := time.Now()
	time.Sleep(5 * time.Second)
	lossy.on.Store(false)
	time.Sleep(4 * time.Second)
	close(stop)
	if err = <-done; err != nil {
		t.Fatal(err)
	}

	clock := func(text string) time.Duration {
		at, err := time.Parse(traceClock, text)
		if err != nil {
			t.Fatal(err)
		}
		return time.Duration(at.Hour())*time.Hour + time.Duration(at.Minute())*time.Minute + time.Duration(at.Second())*time.Second + time.Duration(at.Nanosecond())
	}
	const day = 24 * time.Hour
	offset := func(text string) time.Duration {
		return (clock(text)-clock(start.Format(traceClock))+day+day/2)%day - day/2
	}
	found := serverLogs.await(t, `trace: detail (c=\w+ role=both) why=(\w+_loss) at=(\S+) .* rx_lost=\S+`, 1)
	if found[0][2] != "rx_loss" {
		t.Fatalf("%q", found[0][0])
	}
	if off := offset(found[0][3]); off < -time.Second || off > time.Second {
		t.Errorf("located %v from the start of the loss", off)
	}
	worst := serverLogs.matching(` worst=([\d:.]+),(\w+),(\d+)%`)
	high := 0
	for _, match := range worst {
		share, _ := strconv.Atoi(match[3])
		high = max(high, share)
		if off := offset(match[1]); share >= 10 && (match[2] != "rx" || off < -time.Second || off > 5*time.Second) {
			t.Errorf("%q is %v from the start of the loss", match[0], off)
		}
	}
	if high < 20 || high > 45 {
		t.Errorf("the worst second lost %d%%, want about 30", high)
	}
	if client := clientLogs.matching(`trace: detail c=\w+ role=both why=(\w+_loss)`); len(client) == 0 || client[0][1] != "tx_loss" {
		t.Errorf("client: %q", client)
	}
	for name, logs := range map[string]*testLogger{"server": serverLogs, "client": clientLogs} {
		lines, bytes := logs.matching(`trace: c=.*`), 0
		for _, line := range lines {
			bytes += len(line[0])
		}
		if len(lines) < 2 {
			t.Fatalf("%s: %d lines", name, len(lines))
		}
		t.Logf("%s: %d lines, %d bytes on average, e.g. %s", name, len(lines), bytes/len(lines), lines[1][0])
		if bytes/len(lines) > 500 {
			t.Errorf("%s: %d bytes a line", name, bytes/len(lines))
		}
	}
}

func TestTargetWait(t *testing.T) {
	logs := newTestLogger(t)
	w := &connWatch{logger: logs, label: "c=01234567 role=up"}
	wait := func(host string, age time.Duration) *targetWait {
		target := w.target(M.ParseSocksaddr(host))
		target.asked()
		target.since = target.since.Add(-age)
		return target
	}
	quick := wait("quick.test:443", time.Second)
	quick.answered()
	quick.closed()
	slow := wait("slow.test:443", 8*time.Second)
	slow.connected()
	slow.answered()
	slow.closed() // answered: nothing more
	wait("many.test:443", 8*time.Second).closed()
	wait("many.test:443", 8*time.Second).closed()
	w.targetLogged.Store(1)
	wait("gone.test:443", 11*time.Second).closed()
	if found := logs.matching(`stall: target (\S+)`); len(found) != 2 {
		t.Fatalf("%q", found)
	}
	logs.await(t, `stall: target slow\.test:443: answered 8\.\d\ds after the last data for it; connected in 0\.00s; c=01234567 role=up$`, 1)
	logs.await(t, `stall: target gone\.test:443: closed 11\.\d\ds after the last data for it, no answer; not connected; 2 more not logged; c=01234567 role=up$`, 1)

	w.paired(pairSlowAfter-1, "in time")
	w.paired(3*time.Second, "after the request for %s its download stream came", M.ParseSocksaddr("late.test:443"))
	if found := logs.matching(`stall: pair: (.*)`); len(found) != 1 || found[0][1] != "after the request for late.test:443 its download stream came 3.00s later; c=01234567 role=up" {
		t.Fatalf("%q", found)
	}
}

// What the trace costs: downloads with and without it, taking turns. The
// numbers count without -race only; HACHIMI_METER=1 makes them longer.
func TestTraceCost(t *testing.T) {
	size, rounds := 8<<20, 3
	if os.Getenv("HACHIMI_METER") == "1" {
		size, rounds = 128<<20, 11
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := func(serverLogs, clientLogs logger.Logger, trace bool) *Client {
		server := startLoggedService(t, ctx, fecMode, sizeHandler{}, nil, "127.0.0.1:0", 100_000, false, serverLogs, trace)
		return startClient(t, tracedOptions(t, ctx, fecMode, server, clientLogs))
	}
	clients := map[bool]*Client{
		false: start(log.NewNOPFactory().Logger(), nil, false),
		true:  start(newTestLogger(t), newTestLogger(t), true),
	}
	times := make(map[bool][]time.Duration)
	for i := range rounds {
		for _, trace := range []bool{i%2 == 0, i%2 != 0} {
			elapsed, err := fecDownload(ctx, clients[trace], size)
			if err != nil {
				t.Fatal(err)
			}
			times[trace] = append(times[trace], elapsed)
		}
	}
	speed := func(times []time.Duration) float64 {
		slices.Sort(times)
		return float64(size) * 8e-6 / times[len(times)/2].Seconds()
	}
	off, on := speed(times[false]), speed(times[true])
	t.Logf("trace off %.0f Mbit/s, on %.0f Mbit/s: %.1f%% (medians of %d, %d MiB)", off, on, 100*on/off, rounds, size>>20)
}
