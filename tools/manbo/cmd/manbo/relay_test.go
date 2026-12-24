package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/10ta/sing-box-ut/tools/manbo/internal/backend"
	"github.com/10ta/sing-box-ut/tools/manbo/internal/mimic"
	"github.com/10ta/sing-box-ut/tools/manbo/internal/mimic/mimictest"
)

var testRemote = netip.MustParseAddrPort("198.51.100.20:27029")

// network is a backend in memory whose far end echoes every datagram, with
// the outer port it came from in front.
type network struct {
	mu       sync.Mutex
	address  netip.Addr
	next     uint16
	conns    []*memoryConn
	reserved int
	skew     time.Duration
	started  time.Time
	fail     error
	// setup prepares the n-th connection, counted from 1.
	setup func(n int, c *memoryConn)
}

func newNetwork() *network {
	return &network{address: netip.MustParseAddr("192.0.2.10"), next: 50000, started: time.Now()}
}

func (n *network) Now() time.Duration {
	n.mu.Lock()
	defer n.mu.Unlock()
	return time.Since(n.started) + n.skew
}

func (n *network) Route() (netip.Addr, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.address, nil
}

func (n *network) Close() error { return nil }

func (n *network) Open() (backend.Conn, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.fail != nil {
		return nil, n.fail
	}
	local := netip.AddrPortFrom(n.address, n.next)
	n.next++
	c := &memoryConn{
		network: n, local: local, peer: mimictest.NewPeer(testRemote, local),
		inbound: make(chan []byte, 4096), done: make(chan struct{}),
	}
	n.conns = append(n.conns, c)
	n.reserved++
	if n.setup != nil {
		n.setup(len(n.conns), c)
	}
	return c, nil
}

func (n *network) conn(i int) *memoryConn {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.conns[i]
}

func (n *network) held() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.reserved
}

type memoryConn struct {
	network  *network
	local    netip.AddrPort
	inbound  chan []byte
	done     chan struct{}
	once     sync.Once
	released bool

	mu     sync.Mutex
	peer   *mimictest.Peer
	dead   bool          // nothing arrives
	delay  time.Duration // of answers
	resets int
}

func (c *memoryConn) Local() netip.AddrPort { return c.local }
func (c *memoryConn) MTU() int              { return 1500 }

func (c *memoryConn) deliver(segment []byte) {
	push := func() {
		select {
		case c.inbound <- segment:
		default:
		}
	}
	if c.delay == 0 {
		push() // in order
		return
	}
	time.AfterFunc(c.delay, push)
}

func (c *memoryConn) Send(frame []byte) error {
	segment := bytes.Clone(frame[mimic.Headroom:])
	c.mu.Lock()
	defer c.mu.Unlock()
	if segment[13]&mimic.RST != 0 {
		c.resets++
	}
	if c.dead {
		return nil
	}
	replies, datagram := c.peer.Receive(segment)
	for _, reply := range replies {
		c.deliver(reply)
	}
	if datagram != nil {
		answer := binary.BigEndian.AppendUint16(nil, c.local.Port())
		c.deliver(c.peer.Send(append(answer, datagram...)))
	}
	return nil
}

func (c *memoryConn) Recv(buf []byte) (backend.Received, error) {
	select {
	case segment := <-c.inbound:
		return backend.Received{TCP: buf[:copy(buf, segment)]}, nil
	case <-c.done:
		return backend.Received{}, net.ErrClosed
	}
}

func (c *memoryConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return nil
}

func (c *memoryConn) Release() error {
	_ = c.Close()
	c.network.mu.Lock()
	defer c.network.mu.Unlock()
	if c.released {
		return errors.New("released twice")
	}
	c.released = true
	c.network.reserved--
	return nil
}

type logBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *logBuffer) printf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.text, format+"\n", args...)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func startRelay(t *testing.T, n *network) (*relay, netip.AddrPort, *logBuffer) {
	t.Helper()
	local, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	logs := new(logBuffer)
	r := newRelay(n, testRemote, local, logs.printf, true)
	r.interval = 20 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- r.run() }()
	t.Cleanup(func() {
		r.close()
		if err := <-done; err != nil {
			t.Errorf("run: %v", err)
		}
		if held := n.held(); held != 0 {
			t.Errorf("%d ports are still reserved", held)
		}
		if strings.Contains(logs.String(), "released twice") {
			t.Error("a port was released twice")
		}
	})
	return r, local.LocalAddr().(*net.UDPAddr).AddrPort(), logs
}

type client struct {
	*net.UDPConn
	t *testing.T
}

func dial(t *testing.T, entry netip.AddrPort, source int) client {
	t.Helper()
	conn, err := net.DialUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: source}, net.UDPAddrFromAddrPort(entry))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return client{conn, t}
}

// echo sends text and returns the outer port the far end saw it from.
func (c client) echo(text string, timeout time.Duration) (uint16, error) {
	if _, err := c.Write([]byte(text)); err != nil {
		return 0, err
	}
	buf := make([]byte, 2048)
	_ = c.SetReadDeadline(time.Now().Add(timeout))
	for {
		n, err := c.Read(buf)
		if err != nil {
			return 0, err
		}
		if string(buf[2:n]) == text {
			return binary.BigEndian.Uint16(buf), nil
		}
	}
}

func (c client) mustEcho(text string) uint16 {
	c.t.Helper()
	port, err := c.echo(text, 5*time.Second)
	if err != nil {
		c.t.Fatalf("%q: %v", text, err)
	}
	return port
}

func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !condition(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not in 5s: %s", what)
		}
	}
}

// Four sources through one entry are four paths. One that cannot connect, one
// that is slow and one that is busy do not hold up the fourth, and what is
// probed is what carries the traffic afterwards: the outer port stays.
func TestPathsAreIndependent(t *testing.T) {
	n := newNetwork()
	n.setup = func(i int, c *memoryConn) {
		switch i {
		case 1:
			c.dead = true
		case 2:
			c.delay = 300 * time.Millisecond
		}
	}
	r, entry, _ := startRelay(t, n)
	var clients []client
	for i := range 4 {
		c := dial(t, entry, 0)
		clients = append(clients, c)
		if _, err := c.Write([]byte("open")); err != nil {
			t.Fatal(err)
		}
		eventually(t, "a path for each source", func() bool { return n.held() == i+1 })
	}
	stop := make(chan struct{})
	var busy sync.WaitGroup
	busy.Add(1)
	go func() {
		defer busy.Done()
		load := make([]byte, 1392)
		for {
			select {
			case <-stop:
				return
			default:
				_, _ = clients[2].Write(load)
				time.Sleep(20 * time.Microsecond)
			}
		}
	}()
	port := clients[3].mustEcho("warm up")
	var slowest time.Duration
	for i := range 50 {
		start := time.Now()
		if got := clients[3].mustEcho(fmt.Sprint("probe ", i)); got != port {
			t.Fatalf("the outer port changed from %d to %d", port, got)
		}
		slowest = max(slowest, time.Since(start))
		time.Sleep(5 * time.Millisecond)
	}
	close(stop)
	busy.Wait()
	if slowest > 200*time.Millisecond {
		t.Errorf("a probe took %v beside a busy path", slowest)
	}
	if slow := clients[1].mustEcho("slow"); slow == port {
		t.Error("two sources share an outer port")
	}
	if _, err := clients[0].echo("dead", 50*time.Millisecond); err == nil {
		t.Error("an answer over a dead path")
	}
	if opened := r.stats.opened.Load(); opened != 4 {
		t.Errorf("%d paths opened", opened)
	}
}

// A source port that is closed and bound again within the lifetime of its
// path gets the same outer port. That is what plain UDP does: the server
// sees the same endpoint either way.
func TestSourcePortReuse(t *testing.T) {
	n := newNetwork()
	r, entry, _ := startRelay(t, n)
	first := dial(t, entry, 0)
	port := first.mustEcho("first")
	source := first.LocalAddr().(*net.UDPAddr).Port
	first.Close()
	second := dial(t, entry, source)
	if got := second.mustEcho("second"); got != port {
		t.Fatalf("outer port %d, then %d", port, got)
	}

	// Once the path has been removed it is a new one, on a port that nothing
	// late can reach.
	r.mu.Lock()
	p := r.paths[netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(source))]
	r.mu.Unlock()
	r.remove(p, "test")
	if got := second.mustEcho("third"); got == port {
		t.Fatalf("outer port %d again", got)
	}
	if held := n.held(); held != 2 {
		t.Fatalf("%d ports reserved, want the new one and the one in quarantine", held)
	}
	old := n.conn(0)
	old.deliver(old.peer.Send([]byte("..late")))
	if err := second.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if got, err := second.Read(make([]byte, 100)); err == nil {
		t.Fatalf("%d bytes of the old path arrived", got)
	}
}

func TestNetworkChange(t *testing.T) {
	n := newNetwork()
	r, entry, _ := startRelay(t, n)
	c := dial(t, entry, 0)
	port := c.mustEcho("before")
	n.mu.Lock()
	n.address = netip.MustParseAddr("203.0.113.5")
	n.skew += routeInterval + time.Second
	n.mu.Unlock()
	eventually(t, "the old path goes", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.paths) == 0
	})
	if got := c.mustEcho("after"); got == port {
		t.Fatal("still the old path")
	}
	if local := n.conn(1).Local().Addr(); local != netip.MustParseAddr("203.0.113.5") {
		t.Fatalf("the new path leaves from %v", local)
	}
}

func TestSleep(t *testing.T) {
	n := newNetwork()
	r, entry, logs := startRelay(t, n)
	c := dial(t, entry, 0)
	port := c.mustEcho("before")
	n.mu.Lock()
	n.skew += time.Hour
	n.conns[0].mu.Lock()
	n.conns[0].peer = mimictest.NewPeer(testRemote, n.conns[0].local) // it has given up long ago
	n.conns[0].mu.Unlock()
	n.mu.Unlock()
	eventually(t, "the jump is noticed", func() bool { return strings.Contains(logs.String(), "clock jumped") })
	if got := c.mustEcho("after"); got != port {
		t.Fatalf("outer port %d, then %d", port, got)
	}
	if lost := r.stats.lost.Load(); lost != 0 {
		t.Errorf("%d connections lost", lost)
	}
}

func TestLimitAndRelease(t *testing.T) {
	n := newNetwork()
	r, entry, _ := startRelay(t, n)
	for i := range maxPaths + 10 {
		c := dial(t, entry, 0) // stays open: its port must not be given out again
		if i < maxPaths {
			c.mustEcho("fill")
		} else if _, err := c.echo("too many", 20*time.Millisecond); err == nil {
			t.Fatal("more paths than allowed")
		}
	}
	if dropped := r.stats.dropLimit.Load(); dropped != 10 {
		t.Errorf("%d datagrams dropped at the limit, want 10", dropped)
	}
	n.mu.Lock()
	n.skew += evictAfter - 10*time.Second // less than what counts as sleep
	n.mu.Unlock()
	time.Sleep(100 * time.Millisecond)
	n.mu.Lock()
	n.skew += 15 * time.Second
	n.mu.Unlock()
	c := dial(t, entry, 0)
	c.mustEcho("room again")
}

func TestOpenFailure(t *testing.T) {
	n := newNetwork()
	n.fail = errors.New("no permission")
	r, entry, logs := startRelay(t, n)
	c := dial(t, entry, 0)
	for range 100 {
		_, _ = c.Write([]byte("x"))
	}
	eventually(t, "the error is logged", func() bool { return strings.Contains(logs.String(), "no permission") })
	if errors := r.stats.openErrors.Load(); errors != 1 {
		t.Fatalf("%d attempts for a burst", errors)
	}
	n.mu.Lock()
	n.fail = nil
	n.mu.Unlock()
	eventually(t, "the next attempt works", func() bool {
		_, err := c.echo("again", 100*time.Millisecond)
		return err == nil
	})
}

func TestOversize(t *testing.T) {
	r, entry, logs := startRelay(t, newNetwork())
	c := dial(t, entry, 0)
	c.mustEcho(strings.Repeat("x", 1458)) // the answer is 2 longer: 1460
	c.mustEcho(strings.Repeat("y", 1457))
	if _, err := c.Write(make([]byte, 1461)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it is counted", func() bool { return r.stats.dropOversize.Load() == 1 })
	if !strings.Contains(logs.String(), "1461 bytes") {
		t.Errorf("not logged:\n%s", logs)
	}
}

func TestShutdown(t *testing.T) {
	before := runtime.NumGoroutine()
	n := newNetwork()
	local, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	r := newRelay(n, testRemote, local, func(string, ...any) {}, false)
	done := make(chan error, 1)
	go func() { done <- r.run() }()
	entry := local.LocalAddr().(*net.UDPAddr).AddrPort()
	for range 8 {
		dial(t, entry, 0).mustEcho("hello")
	}
	r.close()
	r.close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if held := n.held(); held != 0 {
		t.Fatalf("%d ports still reserved", held)
	}
	for _, c := range n.conns {
		if c.resets != 1 {
			t.Errorf("%v: %d resets at the end, want 1", c.local, c.resets)
		}
	}
	eventually(t, "all goroutines end", func() bool { return runtime.NumGoroutine() <= before })
}

func TestArguments(t *testing.T) {
	for _, test := range []struct {
		args string
		want string // in the error, "" = accepted
	}{
		{"run -listen 127.0.0.1:27129 -remote 198.51.100.20:27029", ""},
		{"run -listen [::1]:27129 -remote [2001:db8::1]:27029", ""},
		{"run -remote 198.51.100.20:27029", "-listen is required"},
		{"run -listen 127.0.0.1:27129", "-remote is required"},
		{"run -listen 0.0.0.0:27129 -remote 198.51.100.20:27029", "loopback"},
		{"run -listen 192.0.2.1:27129 -remote 198.51.100.20:27029", "loopback"},
		{"run -listen [::1]:27129 -remote 198.51.100.20:27029", "address family"},
		{"run -listen 127.0.0.1:27129 -remote example.com:27029", "literal IP"},
		{"run -listen 127.0.0.1:27129 -remote 127.0.0.1:27029", "another machine"},
		{"run -listen 127.0.0.1:0 -remote 198.51.100.20:27029", "needs a port"},
		{"run -listen 127.0.0.1:1 -remote 198.51.100.20:27029 extra", "unexpected"},
		{"check -remote 198.51.100.20:27029", ""},
	} {
		fields := strings.Fields(test.args)
		_, err := parse(fields[0], fields[1:], new(bytes.Buffer))
		if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
			t.Errorf("%s: %v, want %q", test.args, err, test.want)
		}
	}
}
