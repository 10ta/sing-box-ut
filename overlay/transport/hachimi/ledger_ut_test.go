package hachimi

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// Where the bytes of one download go, and whether the counters of
// hachimi_trace say the same as the wire. FEC on both ends, path selection on
// the client. HACHIMI_METER=1, without -race; HACHIMI_LEDGER_ROUNDS sets the
// downloads per row (20).

// frameSums is a sum for every FEC frame type, windows and generations
// together; index 0: not one of ours.
type frameSums [fecTallyFrame + 1]uint64

func sumsOf(s fecByteSample) frameSums { return frameSums{0, s.source, s.repair, s.plain, s.tally} }

func (s frameSums) add(o frameSums) frameSums {
	for i := range s {
		s[i] += o[i]
	}
	return s
}

func (s frameSums) since(o frameSums) frameSums {
	for i := range s {
		s[i] -= o[i]
	}
	return s
}

func (s frameSums) total() (n uint64) {
	for _, v := range s {
		n += v
	}
	return n
}

// ledgerFlow is one direction of a path at the relay: in is what its sender
// put on the wire, out what was passed on. UDP payload bytes and datagrams.
type ledgerFlow struct{ in, out, inPackets, outPackets frameSums }

func (f ledgerFlow) add(o ledgerFlow) ledgerFlow {
	return ledgerFlow{f.in.add(o.in), f.out.add(o.out), f.inPackets.add(o.inPackets), f.outPackets.add(o.outPackets)}
}

func (f ledgerFlow) since(o ledgerFlow) ledgerFlow {
	return ledgerFlow{f.in.since(o.in), f.out.since(o.out), f.inPackets.since(o.inPackets), f.outPackets.since(o.outPackets)}
}

// ip is what the sender's datagrams take with IPv4 and UDP headers.
func (f ledgerFlow) ip() uint64 { return f.in.total() + 28*f.inPackets.total() }

type ledgerPath struct{ up, down ledgerFlow }

func (p ledgerPath) add(o ledgerPath) ledgerPath {
	return ledgerPath{p.up.add(o.up), p.down.add(o.down)}
}
func (p ledgerPath) since(o ledgerPath) ledgerPath {
	return ledgerPath{p.up.since(o.up), p.down.since(o.down)}
}

// ledgerRelay is the network between the ends: in order, with a fixed delay
// and random loss on the way down. It decrypts a copy of every datagram and
// books it by path (client address) and frame type, on its own sockets, so
// that its books owe nothing to the counters under test.
type ledgerRelay struct {
	listener *net.UDPConn
	server   *net.UDPAddr
	delay    time.Duration
	loss     float64
	fromUp   *meowCodec
	fromDown *meowCodec
	upQueue  chan ledgerDatagram
	dnQueue  chan ledgerDatagram
	done     chan struct{}

	mu        sync.Mutex
	rate      float64       // bytes a second the downlink passes, IPv4 and UDP headers included; 0: any
	room      time.Duration // the most it queues
	free      time.Time     // when it has sent all it holds
	full      uint64        // dropped for want of room
	deepest   time.Duration // the longest queue
	flight    []ledgerFlight
	watching  bool // fills flight
	rand      *rand.Rand
	paths     []*ledgerPath // in the order they appeared
	ports     []int         // of their client
	sockets   []*net.UDPConn
	upstreams map[string]*net.UDPConn
	byClient  map[string]*ledgerPath
}

// ledgerFlight is one datagram that the server put on the wire.
type ledgerFlight struct {
	at    time.Time
	bytes int
}

type ledgerDatagram struct {
	data []byte
	due  time.Time
	kind byte
	flow *ledgerFlow
	send func([]byte) (int, error)
}

func startLedgerRelay(t *testing.T, server M.Socksaddr, password string, delay time.Duration, loss float64) *ledgerRelay {
	t.Helper()
	listener, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	raisePathBuffers(listener)
	r := &ledgerRelay{
		listener: listener, server: server.UDPAddr(), delay: delay, loss: loss,
		fromUp: newMeowCodec(password, true), fromDown: newMeowCodec(password, false),
		upQueue: make(chan ledgerDatagram, 1<<14), dnQueue: make(chan ledgerDatagram, 1<<14), done: make(chan struct{}),
		rand: rand.New(rand.NewSource(1)), upstreams: make(map[string]*net.UDPConn), byClient: make(map[string]*ledgerPath),
	}
	t.Cleanup(func() {
		close(r.done)
		listener.Close()
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, conn := range r.sockets {
			conn.Close()
		}
	})
	go r.line(r.upQueue)
	go r.line(r.dnQueue)
	go r.loop()
	return r
}

func (r *ledgerRelay) line(queue <-chan ledgerDatagram) {
	for {
		select {
		case <-r.done:
			return
		case d := <-queue:
			time.Sleep(time.Until(d.due))
			if _, err := d.send(d.data); err != nil {
				continue
			}
			r.mu.Lock()
			d.flow.out[d.kind] += uint64(len(d.data))
			d.flow.outPackets[d.kind]++
			r.mu.Unlock()
		}
	}
}

func (r *ledgerRelay) take(codec *meowCodec, flow *ledgerFlow, data []byte, down bool, queue chan<- ledgerDatagram, send func([]byte) (int, error)) {
	now := time.Now()
	data = slices.Clone(data)
	kind := byte(0)
	if frame, ok := codec.Decode(slices.Clone(data), nil); ok && fecKind(frame[0]) <= fecArrivalFrame {
		switch kind = fecKind(frame[0]); kind {
		case fecWindowSource:
			kind = fecSourceFrame
		case fecWindowRepair:
			kind = fecRepairFrame
		case fecArrivalFrame:
			kind = fecTallyFrame
		}
	}
	r.mu.Lock()
	flow.in[kind] += uint64(len(data))
	flow.inPackets[kind]++
	drop, due := false, now
	if down {
		size := len(data) + 28
		if r.watching {
			r.flight = append(r.flight, ledgerFlight{now, size})
		}
		if r.rate > 0 {
			if r.free.Before(now) {
				r.free = now
			}
			if drop = r.free.Sub(now) > r.room; drop {
				r.full++
			} else {
				r.free = r.free.Add(time.Duration(float64(size) / r.rate * float64(time.Second)))
				r.deepest = max(r.deepest, r.free.Sub(now))
				due = r.free
			}
		}
		// What is lost is lost behind the bottleneck.
		drop = drop || r.loss > 0 && r.rand.Float64() < r.loss
	}
	r.mu.Unlock()
	if !drop {
		queue <- ledgerDatagram{data, due.Add(r.delay), kind, flow, send}
	}
}

func (r *ledgerRelay) loop() {
	buffer := make([]byte, 65535)
	for {
		n, client, err := r.listener.ReadFromUDP(buffer)
		if err != nil {
			return
		}
		key := client.String()
		r.mu.Lock()
		path, upstream := r.byClient[key], r.upstreams[key]
		if path == nil {
			if upstream, err = net.DialUDP("udp4", nil, r.server); err != nil {
				r.mu.Unlock()
				return
			}
			raisePathBuffers(upstream)
			r.sockets = append(r.sockets, upstream)
			path = new(ledgerPath)
			r.byClient[key], r.upstreams[key] = path, upstream
			r.paths = append(r.paths, path)
			r.ports = append(r.ports, client.Port)
			go r.back(path, upstream, client)
		}
		r.mu.Unlock()
		r.take(r.fromUp, &path.up, buffer[:n], false, r.upQueue, upstream.Write)
	}
}

func (r *ledgerRelay) back(path *ledgerPath, upstream *net.UDPConn, client *net.UDPAddr) {
	buffer := make([]byte, 65535)
	for {
		n, err := upstream.Read(buffer)
		if err != nil {
			return
		}
		r.take(r.fromDown, &path.down, buffer[:n], true, r.dnQueue, func(b []byte) (int, error) { return r.listener.WriteToUDP(b, client) })
	}
}

// next makes a new path of every address from here on, and returns how many
// there were: the system gives the port of a closed socket to another one.
func (r *ledgerRelay) next() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.byClient)
	clear(r.upstreams)
	return len(r.paths)
}

// ledgerMain finds the path that a client shook hands on: its own port, among
// the paths since the client began. The first new path need not be it: a
// candidate of the client before can still appear.
type ledgerMain struct {
	client *Client
	from   int
}

func (m ledgerMain) port() int {
	if conn := m.client.fecConn.Load(); conn != nil {
		return int(M.SocksaddrFromNet(conn.LocalAddr()).Port)
	}
	return 0
}

// books returns that path, and the sum of the others: candidates of path
// selection.
func (r *ledgerRelay) books(first ledgerMain) (conn, others ledgerPath) {
	port, found := first.port(), false
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := first.from; i < len(r.paths); i++ {
		if !found && r.ports[i] == port { // a later client can get the port too
			found = true
			conn = *r.paths[i]
		} else {
			others = others.add(*r.paths[i])
		}
	}
	return conn, others
}

// ledgerHandler also hands over the server's watch of the connection.
type ledgerHandler struct {
	sizeHandler
	watch *atomic.Pointer[connWatch]
}

func (h ledgerHandler) NewConnectionEx(ctx context.Context, c net.Conn, source, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
	if conn, ok := c.(*serverConn); ok && conn.target != nil {
		h.watch.Store(conn.target.watch)
	}
	h.sizeHandler.NewConnectionEx(ctx, c, source, destination, onClose)
}

type ledger struct {
	relay                  *ledgerRelay
	watch                  *atomic.Pointer[connWatch]
	serverLogs, clientLogs *testLogger
	options                ClientOptions
	switches               atomic.Int32
	mains                  []ledgerMain
}

func startLedger(t *testing.T, ctx context.Context, delay time.Duration, loss float64) *ledger {
	t.Helper()
	return startLedgerWith(t, ctx, delay, loss, congestion.Options{Limiter: congestion.NewRateLimiter(100_000_000 / 8)})
}

// startLedgerWith takes the settings of the server's senders.
func startLedgerWith(t *testing.T, ctx context.Context, delay time.Duration, loss float64, sender congestion.Options) *ledger {
	t.Helper()
	l := &ledger{watch: new(atomic.Pointer[connWatch]), serverLogs: new(testLogger), clientLogs: new(testLogger)}
	server := startServiceWith(t, ctx, nil, "127.0.0.1:0", ServiceOptions{
		Logger: l.serverLogs, Trace: true, MeowPassword: fecMode.meow, MeowFEC: fecMode.fec,
		Handler: ledgerHandler{watch: l.watch}, Congestion: sender,
	})
	l.relay = startLedgerRelay(t, server, fecMode.meow, delay, loss)
	l.options = tracedOptions(t, ctx, fecMode, M.SocksaddrFromNet(l.relay.listener.LocalAddr()), l.clientLogs)
	l.options.ChromeParrot = true
	// Candidates are measured but never win: all paths are equal, and the books
	// are those of one path.
	l.options.PathSelection = PathSelectionOptions{Enabled: true, Margin: time.Second}
	return l
}

// open starts a client; first finds its handshake path.
func (l *ledger) open(t *testing.T, ctx context.Context) (client *Client, first ledgerMain) {
	t.Helper()
	options := l.options
	options.TLSConfig = clientTLS(t, ctx) // nothing kept from the last client
	client, err := NewClient(options)
	if err != nil {
		t.Fatal(err)
	}
	client.onPathSwitch = func() { l.switches.Add(1) }
	first = ledgerMain{client, l.relay.next()}
	l.mains = append(l.mains, first)
	return client, first
}

type ledgerState struct {
	clientTx, clientRx, serverTx, serverRx frameSums
	rebuilt, quicLost                      uint64
	conn, others                           ledgerPath
}

func (l *ledger) state(client *Client, first ledgerMain) (s ledgerState) {
	if conn := client.fecConn.Load(); conn != nil {
		s.clientTx, s.clientRx = sumsOf(conn.stats.tx.sample()), sumsOf(conn.stats.rx.sample())
		s.rebuilt = conn.stats.Rebuilt.Load()
	}
	if w := l.watch.Load(); w != nil {
		stats := w.stats()
		s.serverTx, s.serverRx = sumsOf(stats.tx.sample()), sumsOf(stats.rx.sample())
		s.quicLost = w.quicConn.ConnectionStats().PacketsLost
	}
	s.conn, s.others = l.relay.books(first)
	return s
}

func (s *ledgerState) balanced() bool {
	return s.clientTx == s.conn.up.in && s.serverRx == s.conn.up.out && s.serverTx == s.conn.down.in && s.clientRx == s.conn.down.out
}

// settle waits at least that long, and then until no datagram is under way on
// the connection's path: all four counters agree with the wire. The path need
// not fall silent: it carries the acknowledgments of the probes of others.
func (l *ledger) settle(client *Client, first ledgerMain, atLeast time.Duration) (s ledgerState) {
	time.Sleep(atLeast)
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		if s = l.state(client, first); s.balanced() || time.Now().After(deadline) {
			return s
		}
	}
}

type ledgerSample struct {
	handshake, first, done time.Duration
	window                 ledgerState // what the download added
	closeRx                uint64      // of fec_close; 0: no line
	balanced               bool
}

func (l *ledger) download(ctx context.Context, client *Client, first ledgerMain, size int, before ledgerState) (s ledgerSample, err error) {
	start := time.Now()
	if _, err = client.offer(ctx); err != nil {
		return s, err
	}
	s.handshake = time.Since(start)
	c, err := client.DialConn(ctx, M.ParseSocksaddr("size.test:80"))
	if err != nil {
		return s, err
	}
	defer c.Close()
	if err = c.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		return s, err
	}
	got := make([]byte, size)
	if _, err = c.Write(binary.BigEndian.AppendUint32(nil, uint32(size))); err != nil {
		return s, err
	}
	if _, err = io.ReadFull(c, got[:1]); err != nil {
		return s, err
	}
	s.first = time.Since(start)
	if _, err = io.ReadFull(c, got[1:]); err != nil {
		return s, err
	}
	s.done = time.Since(start)
	c.Close()
	for i, b := range got {
		if b != fecPayloadByte(i) {
			return s, fmt.Errorf("byte %d corrupted", i)
		}
	}
	after := l.settle(client, first, 2*l.relay.delay+100*time.Millisecond) // late repairs, acknowledgments
	s.balanced = after.balanced()
	s.window = ledgerState{
		after.clientTx.since(before.clientTx), after.clientRx.since(before.clientRx),
		after.serverTx.since(before.serverTx), after.serverRx.since(before.serverRx),
		after.rebuilt - before.rebuilt, saturatingSub(after.quicLost, before.quicLost),
		after.conn.since(before.conn), after.others.since(before.others),
	}
	return s, nil
}

// ledgerRank is the nearest-rank percentile.
func ledgerRank(values []time.Duration, percent int) time.Duration {
	values = slices.Sorted(slices.Values(values))
	return values[(percent*len(values)+99)/100-1].Round(time.Millisecond)
}

func (l *ledger) report(t *testing.T, name string, size int, samples []ledgerSample, planned int) {
	t.Helper()
	if len(samples) == 0 {
		t.Errorf("%s: 0 of %d", name, planned)
		return
	}
	var first, done, handshake []time.Duration
	var sum ledgerState
	var closeRx, closeOf uint64
	var closes, unbalanced int
	for _, s := range samples {
		first, done, handshake = append(first, s.first), append(done, s.done), append(handshake, s.handshake)
		sum.conn, sum.others = sum.conn.add(s.window.conn), sum.others.add(s.window.others)
		sum.rebuilt += s.window.rebuilt
		sum.quicLost += s.window.quicLost
		if s.closeRx > 0 {
			closes++
			closeRx += s.closeRx
			closeOf += s.window.clientRx.total()
		}
		if !s.balanced {
			unbalanced++
		}
	}
	n := float64(len(samples))
	kib := func(v uint64) float64 { return float64(v) / n / 1024 }
	row := func(f ledgerFlow) string {
		return fmt.Sprintf("%.1f/%.1f/%.1f/%.2f", kib(f.in[1]), kib(f.in[2]), kib(f.in[3]), kib(f.in[4]))
	}
	extra := func(ip uint64) float64 { return 100 * (float64(ip)/n/float64(size) - 1) }
	conn, others := sum.conn.up.ip()+sum.conn.down.ip(), sum.others.up.ip()+sum.others.down.ip()
	t.Logf("%s ok=%d/%d handshake=%v first=%v/%v done=%v/%v (p50/p95) goodput=%.1f Mbit/s",
		name, len(samples), planned, ledgerRank(handshake, 50), ledgerRank(first, 50), ledgerRank(first, 95),
		ledgerRank(done, 50), ledgerRank(done, 95), float64(size)*8e-6/ledgerRank(done, 50).Seconds())
	t.Logf("%s KiB src/rep/plain/tally down=%s up=%s candidates down=%s up=%s; IP extra %.1f%%, with candidates %.1f%%; rebuilt %.1f quic_lost %.1f; unbalanced %d; fec_close %d lines, %.1f%% of rx",
		name, row(sum.conn.down), row(sum.conn.up), row(sum.others.down), row(sum.others.up),
		extra(conn), extra(conn+others), float64(sum.rebuilt)/n, float64(sum.quicLost)/n, unbalanced, closes, 100*float64(closeRx)/float64(max(closeOf, 1)))
}

// logged adds up the a/b/c fields of a name over all trace lines.
func (l *ledger) logged(logs *testLogger, name string) (sums [3]uint64) {
	field := regexp.MustCompile(` ` + name + `=(\d+)/(\d+)/(\d+)`)
	for _, line := range logs.matching(`trace: c=.*`) {
		if found := field.FindStringSubmatch(line[0]); found != nil {
			for i := range sums {
				v, _ := strconv.ParseUint(found[i+1], 10, 64)
				sums[i] += v
			}
		}
	}
	return sums
}

func ledgerRounds() int {
	if n, err := strconv.Atoi(os.Getenv("HACHIMI_LEDGER_ROUNDS")); err == nil && n > 0 {
		return n
	}
	return 20
}

// Datagrams the system dropped for want of socket buffer, on Linux.
func ledgerDrops() string {
	content, _ := os.ReadFile("/proc/net/snmp")
	var names []string
	for line := range strings.Lines(string(content)) {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "Udp:" {
			continue
		}
		if names == nil {
			names = fields
		} else if i := slices.Index(names, "RcvbufErrors"); i > 0 && i < len(fields) {
			return fields[i]
		}
	}
	return "unknown"
}

func TestDownloadLedger(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 for the download ledger")
	}
	for _, link := range []struct {
		name string
		loss float64
	}{{"clean", 0}, {"loss13", 0.13}} {
		t.Run(link.name, func(t *testing.T) { testDownloadLedger(t, link.loss) })
	}
}

func testDownloadLedger(t *testing.T, loss float64) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	l := startLedger(t, ctx, 30*time.Millisecond, loss)
	rounds, sizes, drops := ledgerRounds(), []int{100 << 10, 1 << 20}, ledgerDrops()
	samples := make(map[string][]ledgerSample)
	failed := 0
	keep := func(name string, s ledgerSample, err error) {
		if err != nil {
			failed++
			t.Logf("%s failed: %v", name, err)
			return
		}
		samples[name] = append(samples[name], s)
	}
	closeLine := regexp.MustCompile(` rx=(\d+)/(\d+)/(\d+)/(\d+) rebuilt=`)
	closed := func(before int) (n uint64) {
		lines := l.clientLogs.matching(`fec_close .*`)
		if len(lines) != before+1 {
			return 0
		}
		if found := closeLine.FindStringSubmatch(lines[before][0]); found != nil {
			for _, text := range found[1:] {
				v, _ := strconv.ParseUint(text, 10, 64)
				n += v
			}
		}
		return n
	}
	one := func(name string, client *Client, first ledgerMain, size int, before ledgerState) {
		lines := len(l.clientLogs.matching(`fec_close `))
		s, err := l.download(ctx, client, first, size, before)
		s.closeRx = closed(lines)
		keep(name, s, err)
	}

	for range rounds {
		for _, size := range sizes {
			l.watch.Store(nil)
			client, first := l.open(t, ctx)
			one(fmt.Sprint("cold ", size), client, first, size, ledgerState{})
			client.CloseWithError(io.EOF)
		}
	}
	l.watch.Store(nil)
	client, first := l.open(t, ctx)
	if _, err := l.download(ctx, client, first, 1<<20, ledgerState{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second) // the first candidate has its samples
	for range rounds {
		for _, size := range sizes {
			time.Sleep(1100 * time.Millisecond) // fec_close: at most one a second
			one(fmt.Sprint("warm ", size), client, first, size, l.settle(client, first, 0))
		}
	}
	client.CloseWithError(io.EOF)
	time.Sleep(time.Second) // both ends log the rest

	for _, kind := range []string{"cold ", "warm "} {
		for _, size := range sizes {
			l.report(t, fmt.Sprint(kind, size), size, samples[fmt.Sprint(kind, size)], rounds)
		}
	}
	var wire ledgerPath
	for _, first := range l.mains {
		conn, _ := l.relay.books(first)
		wire = wire.add(conn)
	}
	three := func(s frameSums) string { return fmt.Sprintf("%d/%d/%d", s[1]>>10, s[2]>>10, (s[3]+s[4])>>10) }
	kib := func(v [3]uint64) string { return fmt.Sprintf("%d/%d/%d", v[0], v[1], v[2]) }
	t.Logf("all %d connections, KiB in the trace lines against the wire: server tx_kib %s of %s, rx_kib %s of %s; client tx_kib %s of %s, rx_kib %s of %s",
		len(l.mains), kib(l.logged(l.serverLogs, "tx_kib")), three(wire.down.in), kib(l.logged(l.serverLogs, "rx_kib")), three(wire.up.out),
		kib(l.logged(l.clientLogs, "tx_kib")), three(wire.up.in), kib(l.logged(l.clientLogs, "rx_kib")), three(wire.down.out))
	t.Logf("downlink frames sent %d, delivered %d; server tx_net %s, client rx_net %s (arrived/lost/rebuilt); switches %d; UDP buffer drops %s to %s",
		wire.down.inPackets.total(), wire.down.outPackets.total(), kib(l.logged(l.serverLogs, "tx_net")), kib(l.logged(l.clientLogs, "rx_net")),
		l.switches.Load(), drops, ledgerDrops())

	if failed > 0 {
		t.Errorf("%d downloads failed", failed)
	}
	if n := l.switches.Load(); n > 0 {
		t.Errorf("%d switches between equal paths: the rows mix paths", n)
	}
	if wire.up.in[0]+wire.down.in[0] > 0 {
		t.Error("datagrams on the wire that are no FEC frames")
	}
	for name, rows := range samples {
		for i, s := range rows {
			if !s.balanced && ledgerDrops() == drops {
				w := s.window
				t.Errorf("%s #%d: counters and wire differ: client tx %v wire %v, server rx %v wire %v, server tx %v wire %v, client rx %v wire %v",
					name, i, w.clientTx, w.conn.up.in, w.serverRx, w.conn.up.out, w.serverTx, w.conn.down.in, w.clientRx, w.conn.down.out)
				break
			}
		}
	}
}

// How long after a download the server learns what became of it: tx_net comes
// from tallies, which the client sends only when something arrives.
func TestTallyLag(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 for the tally lag")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	l := startLedger(t, ctx, 30*time.Millisecond, 0)
	for _, size := range []int{100 << 10, 1 << 20} {
		for range 2 {
			l.watch.Store(nil)
			client, first := l.open(t, ctx)
			if _, err := l.download(ctx, client, first, size, ledgerState{}); err != nil {
				t.Fatal(err)
			}
			end := time.Now()
			stats := l.watch.Load().stats()
			var seen *fecTally
			line := ""
			for time.Since(end) < 13*time.Second {
				if tally := stats.peer.Load(); tally != seen {
					seen = tally
					conn, _ := l.relay.books(first)
					line += fmt.Sprintf(" +%.1fs %d of %d;", time.Since(end).Seconds(), tally.arrived+tally.lost, conn.down.inPackets.total())
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Logf("tally after %d bytes, frames the server knows about of those sent:%s", size, line)
			client.CloseWithError(io.EOF)
		}
	}
}
