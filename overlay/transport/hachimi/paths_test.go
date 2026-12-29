package hachimi

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// routeRelay stands in for routes that depend on the client's source port:
// every client address gets its own upstream socket to the server (so the
// server sees a new address, as behind a NAT) and the one-way delay that
// delay(index) gives the index-th client address seen. A negative delay
// drops the datagram. The callback runs concurrently in both directions.
type routeRelay struct {
	listener *net.UDPConn
	server   *net.UDPAddr
	delay    func(index int) time.Duration
	observe  func([]byte)

	access sync.Mutex
	routes map[string]*relayRoute
}

type relayRoute struct {
	upstream *net.UDPConn
	index    int
}

func startRouteRelay(t *testing.T, server M.Socksaddr, delay func(index int) time.Duration, observe func([]byte)) M.Socksaddr {
	t.Helper()
	listener, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	relay := &routeRelay{
		listener: listener,
		server:   server.UDPAddr(),
		delay:    delay,
		observe:  observe,
		routes:   make(map[string]*relayRoute),
	}
	t.Cleanup(func() {
		listener.Close()
		relay.access.Lock()
		for _, route := range relay.routes {
			route.upstream.Close()
		}
		relay.access.Unlock()
	})
	go relay.loop()
	return M.SocksaddrFromNet(listener.LocalAddr())
}

func (r *routeRelay) loop() {
	buffer := make([]byte, 65535)
	for {
		n, client, err := r.listener.ReadFromUDP(buffer)
		if err != nil {
			return
		}
		r.access.Lock()
		route, loaded := r.routes[client.String()]
		if !loaded {
			upstream, err := net.DialUDP("udp", nil, r.server)
			if err != nil {
				r.access.Unlock()
				return
			}
			route = &relayRoute{upstream: upstream, index: len(r.routes)}
			r.routes[client.String()] = route
			go r.back(route, client)
		}
		r.access.Unlock()
		if r.observe != nil {
			r.observe(buffer[:n])
		}
		delay := r.delay(route.index)
		if delay < 0 {
			continue
		}
		packet := append([]byte(nil), buffer[:n]...)
		time.AfterFunc(delay, func() { _, _ = route.upstream.Write(packet) })
	}
}

func (r *routeRelay) back(route *relayRoute, client *net.UDPAddr) {
	buffer := make([]byte, 65535)
	for {
		n, err := route.upstream.Read(buffer)
		if err != nil {
			return
		}
		if r.observe != nil {
			r.observe(buffer[:n])
		}
		delay := r.delay(route.index)
		if delay < 0 {
			continue
		}
		packet := append([]byte(nil), buffer[:n]...)
		time.AfterFunc(delay, func() { _, _ = r.listener.WriteToUDP(packet, client) })
	}
}

// testLogger keeps the client's log lines and prints the first and last
// ones if the test fails.
type testLogger struct {
	access sync.Mutex
	lines  []string
}

func newTestLogger(t *testing.T) *testLogger {
	l := &testLogger{}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		l.access.Lock()
		defer l.access.Unlock()
		for i, line := range l.lines {
			if i < 15 || i >= len(l.lines)-15 {
				t.Log(line)
			}
		}
	})
	return l
}

// has reports whether a line contains prefix and one of the alternatives.
func (l *testLogger) has(prefix string, alternatives ...string) bool {
	l.access.Lock()
	defer l.access.Unlock()
	for _, line := range l.lines {
		if !strings.Contains(line, prefix) {
			continue
		}
		for _, alternative := range alternatives {
			if strings.Contains(line, alternative) {
				return true
			}
		}
	}
	return false
}

func (l *testLogger) add(level string, args ...any) {
	l.access.Lock()
	l.lines = append(l.lines, level+" "+fmt.Sprint(args...))
	l.access.Unlock()
}

func (l *testLogger) Trace(args ...any) { l.add("trace", args...) }
func (l *testLogger) Debug(args ...any) { l.add("debug", args...) }
func (l *testLogger) Info(args ...any)  { l.add("info", args...) }
func (l *testLogger) Warn(args ...any)  { l.add("warn", args...) }
func (l *testLogger) Error(args ...any) { l.add("error", args...) }
func (l *testLogger) Fatal(args ...any) { l.add("fatal", args...) }
func (l *testLogger) Panic(args ...any) { l.add("panic", args...) }

// echoOnce writes size random bytes on conn and reads them back.
func echoOnce(t *testing.T, conn net.Conn, size int) time.Duration {
	t.Helper()
	payload := make([]byte, size)
	_, _ = rand.Read(payload)
	start := time.Now()
	if _, err := conn.Write(payload); err != nil {
		t.Fatal("write: ", err)
	}
	echoed := make([]byte, size)
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(conn, echoed); err != nil {
		t.Fatal("read echo: ", err)
	}
	if !bytes.Equal(payload, echoed) {
		t.Fatal("TCP echo differs")
	}
	return time.Since(start)
}

func udpEchoOnce(t *testing.T, packetConn net.PacketConn) {
	t.Helper()
	destination := M.ParseSocksaddr("1.2.3.4:53")
	buffer := make([]byte, 2048)
	for range 5 {
		if _, err := packetConn.WriteTo([]byte("ping"), destination); err != nil {
			t.Fatal(err)
		}
		packetConn.SetReadDeadline(time.Now().Add(time.Second))
		n, _, err := packetConn.ReadFrom(buffer)
		if err == nil && string(buffer[:n]) == "ping" {
			return
		}
	}
	t.Fatal("no UDP echo")
}

// The handshake goes over the slow route (60 ms each way); the candidates
// get fast ones (5 ms). The client must move the connection over, keep the
// TCP stream and UDP session opened before the switch, and the server must
// follow (the echo then takes the fast route's round trip).
func TestPathSelectionSwitches(t *testing.T) {
	for _, mode := range append(testObfs, adaptiveMode, fecMode) {
		t.Run(mode.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			server := startService(t, ctx, mode)
			var observe func([]byte)
			var malformed atomic.Int64
			if mode.meow != "" {
				// Inspect both directions at the UDP relay, including the
				// handshake and path validation, not just codec unit tests.
				observe = func(packet []byte) {
					if len(packet) <= meowOverhead || len(packet) > meowMaxDatagram {
						malformed.Add(1)
					}
				}
				t.Cleanup(func() {
					if n := malformed.Load(); n != 0 {
						t.Errorf("%d out-of-range Meow datagrams", n)
					}
				})
			}
			relay := startRouteRelay(t, server, func(index int) time.Duration {
				if index == 0 {
					return 60 * time.Millisecond
				}
				return 5 * time.Millisecond
			}, observe)
			logger := newTestLogger(t)
			client, err := NewClient(ClientOptions{
				Context:         ctx,
				Dialer:          N.SystemDialer,
				Logger:          logger,
				Trace:           true,
				ServerAddress:   relay,
				MeowPassword:    mode.meow,
				MeowAdaptiveMTU: mode.adaptive,
				MeowFEC:         mode.fec,
				Password:        testPassword,
				TLSConfig:       clientTLS(t, ctx),
				PathSelection:   PathSelectionOptions{Enabled: true, ProbeInterval: 100 * time.Millisecond},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseWithError(io.EOF)
			var switches atomic.Int32
			switched := make(chan struct{}, 1)
			client.onPathSwitch = func() {
				switches.Add(1)
				select {
				case switched <- struct{}{}:
				default:
				}
			}

			conn, err := client.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if rtt := echoOnce(t, conn, 1024); rtt < 100*time.Millisecond {
				t.Fatalf("echo before the switch took %v, want the slow route (≥ 120 ms)", rtt)
			}
			packetConn, err := client.ListenPacket(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer packetConn.Close()
			initialAddr := packetConn.LocalAddr().String()
			udpEchoOnce(t, packetConn)

			select {
			case <-switched:
			case <-time.After(20 * time.Second):
				t.Fatal("no path switch")
			}
			if packetConn.LocalAddr().String() == initialAddr {
				t.Fatal("UDP session kept the old local address")
			}
			// let the server follow: its address changes on the next packet
			echoOnce(t, conn, 1024)
			var best time.Duration
			for range 5 {
				rtt := echoOnce(t, conn, 1024)
				if best == 0 || rtt < best {
					best = rtt
				}
			}
			if best > 60*time.Millisecond {
				t.Fatalf("echo after the switch took %v, want the fast route (~10 ms)", best)
			}
			echoOnce(t, conn, 1<<20)
			udpEchoOnce(t, packetConn)
			// once on the best route there is nothing better to move to
			time.Sleep(2 * time.Second)
			if n := switches.Load(); n > 2 {
				t.Fatalf("%d switches between equal fast routes", n)
			}
			if !logger.has("after switch +", "TCP writes completed") || !logger.has("after switch +", "QUIC tx") {
				t.Fatal("missing post-migration byte counts")
			}
			// the rounds after a switch log the new sender's state
			if !logger.has("after switch +", "sender startup", "sender probe_bw", "sender drain") {
				t.Fatal("no trace of the new sender after the switch")
			}
		})
	}
}

// With the default interval of 1 s, a fresh connection on a slow route must
// not wait ten rounds for a better one, and must stay where it is when no
// route is clearly better.
func TestPathSelectionFresh(t *testing.T) {
	ms := time.Millisecond
	for _, c := range []struct {
		name   string
		oneWay []time.Duration // handshake route, then the candidates
		within time.Duration   // 0 = stays
	}{
		{"slow handshake route", []time.Duration{115 * ms, 150 * ms, 45 * ms, 100 * ms}, 3 * time.Second},
		// The server has room for the next candidates only 5 s after the
		// first ones fell silent.
		{"first candidates slow too", []time.Duration{115 * ms, 118 * ms, 112 * ms, 120 * ms, 45 * ms}, 15 * time.Second},
		// Long routes: 15 % of the round trip is 45 ms, which a busy machine
		// does not add to the current route alone.
		{"nothing clearly better", []time.Duration{150 * ms, 145 * ms, 147 * ms, 215 * ms}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			server := startService(t, ctx, fecMode)
			relay := startRouteRelay(t, server, func(index int) time.Duration {
				return c.oneWay[min(index, len(c.oneWay)-1)]
			}, nil)
			client, err := NewClient(ClientOptions{
				Context:       ctx,
				Dialer:        N.SystemDialer,
				Logger:        newTestLogger(t),
				ServerAddress: relay,
				MeowPassword:  fecMode.meow,
				MeowFEC:       true,
				Password:      testPassword,
				TLSConfig:     clientTLS(t, ctx),
				PathSelection: PathSelectionOptions{Enabled: true},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseWithError(io.EOF)
			switched := make(chan time.Time, 16)
			client.onPathSwitch = func() { switched <- time.Now() }
			conn, err := client.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			start := time.Now()
			echoOnce(t, conn, 1024)
			if c.within == 0 {
				select {
				case <-switched:
					t.Fatal("moved to a route that is not clearly better")
				case <-time.After(12 * time.Second):
				}
				return
			}
			select {
			case at := <-switched:
				t.Logf("left the slow route after %v", at.Sub(start).Round(ms))
				if at.Sub(start) > c.within {
					t.Fatalf("want at most %v", c.within)
				}
			case <-time.After(25 * time.Second):
				t.Fatal("no path switch")
			}
			echoOnce(t, conn, 1024)
			if rtt := echoOnce(t, conn, 1024); rtt > 180*ms {
				t.Fatalf("echo after the switch took %v, want the fast route (90 ms)", rtt)
			}
			time.Sleep(3 * time.Second)
			if n := len(switched); n != 0 {
				t.Fatalf("%d more switches on the best route", n)
			}
		})
	}
}

func TestPathSelectionOptions(t *testing.T) {
	options := PathSelectionOptions{Enabled: true}
	if err := options.normalize(false); err != nil {
		t.Fatal(err)
	}
	if options.Candidates != 3 || options.ProbeInterval != time.Second || options.Margin != 20*time.Millisecond {
		t.Fatalf("defaults %+v", options)
	}
	options = PathSelectionOptions{Enabled: true}
	if err := options.normalize(true); err != nil || options.Candidates != 1 {
		t.Fatalf("parrot default: %+v %v", options, err)
	}
	for _, bad := range []PathSelectionOptions{
		{Enabled: true, Candidates: 4},
		{Enabled: true, Candidates: -1},
		{Enabled: true, ProbeInterval: 10 * time.Millisecond},
		{Enabled: true, Margin: -time.Millisecond},
	} {
		if err := bad.normalize(false); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	parrot := PathSelectionOptions{Enabled: true, Candidates: 2}
	if err := parrot.normalize(true); err == nil {
		t.Error("2 candidates accepted with the Chrome parrot")
	}
	off := PathSelectionOptions{Candidates: 99}
	if err := off.normalize(false); err != nil {
		t.Error("disabled options checked: ", err)
	}
	_, err := NewClient(ClientOptions{
		ServerAddress: M.ParseSocksaddr("127.0.0.1:1"),
		ServerPorts:   []string{"1000:1010"},
		TLSConfig:     clientTLS(t, context.Background()),
		PathSelection: PathSelectionOptions{Enabled: true},
	})
	if err == nil {
		t.Error("path selection accepted with port hopping")
	}
}

func TestPathSamples(t *testing.T) {
	var samples pathSamples
	if samples.probeTimeout() != pathProbeTimeout0 {
		t.Fatal("timeout without samples")
	}
	for i := range 25 {
		rtt := time.Duration(200+i) * time.Millisecond
		if i%5 == 0 {
			rtt = 0 // lost
		}
		samples.add(rtt)
	}
	if len(samples.rtt) != pathWindow {
		t.Fatalf("window holds %d", len(samples.rtt))
	}
	// kept: samples 5..24, of which 5, 10, 15, 20 lost
	if got := samples.loss(); got != 0.2 {
		t.Fatalf("loss %v", got)
	}
	if median := samples.median(); median < 210*time.Millisecond || median > 220*time.Millisecond {
		t.Fatalf("median %v", median)
	}
	if timeout := samples.probeTimeout(); timeout != 2*samples.median() {
		t.Fatalf("timeout %v", timeout)
	}
	samples.reset()
	for range 5 {
		samples.add(time.Millisecond)
	}
	if samples.probeTimeout() != pathProbeTimeoutMin {
		t.Fatal("timeout floor")
	}
	if samples.loss() != 0 {
		t.Fatal("no loss")
	}
}

func TestPathWins(t *testing.T) {
	ms := func(n int) time.Duration { return time.Duration(n) * time.Millisecond }
	for _, c := range []struct {
		name        string
		median      time.Duration
		loss        float64
		currentRTT  time.Duration
		currentLoss float64
		margin      time.Duration
		want        bool
	}{
		// candidate latency and loss trade-offs
		{"faster but 16.7 % loss", ms(151), 2.0 / 12, ms(188), 0.002, ms(20), false},
		{"much faster, 9.1 % loss", ms(106), 1.0 / 11, ms(231), 0.003, ms(20), true},
		{"faster, no loss", ms(55), 0, ms(84), 0, ms(20), true},
		// the current path's own loss never helps a candidate
		{"current lossy under load, small gain", ms(160), 0, ms(180), 0.05, ms(20), false},
		{"same loss, 15 % faster", ms(170), 0.05, ms(200), 0.05, ms(20), true},
		{"within 15 %", ms(175), 0, ms(200), 0, ms(20), false},
		{"margin above 15 %", ms(60), 0, ms(84), 0, ms(30), false},
	} {
		if got, _ := pathWins(c.median, c.loss, c.currentRTT, c.currentLoss, c.margin); got != c.want {
			t.Errorf("%s: wins %v, want %v", c.name, got, c.want)
		}
	}
}

type upstreamWrapper struct {
	net.Conn
	upstream any
}

func (w upstreamWrapper) Upstream() any { return w.upstream }

func TestRaisePathBuffers(t *testing.T) {
	socket, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	raw, err := socket.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	before := socketBufferSizes(t, raw)
	// two wrappers, as the dialer's udpConn and connection tracking stack them
	raisePathBuffers(upstreamWrapper{Conn: socket, upstream: upstreamWrapper{Conn: socket, upstream: socket}})
	after := socketBufferSizes(t, raw)
	for i, name := range []string{"receive", "send"} {
		if before[i] < 0 || after[i] < 0 {
			t.Skipf("%s buffer size not readable here", name)
		}
		if after[i] < pathBufferSize && after[i] <= before[i] {
			t.Errorf("%s buffer: %d bytes before, %d after; want it raised (towards %d)", name, before[i], after[i], pathBufferSize)
		}
	}
	// nothing to raise: must neither panic nor loop
	raisePathBuffers(plainPathConn{})
	raisePathBuffers(nil)
}

func TestPathSocketSwitchAndRetire(t *testing.T) {
	newSocket := func() *pathSocket {
		local, remote := net.Pipe()
		socket := newPathSocket(local)
		t.Cleanup(func() { socket.Close(); remote.Close() })
		return socket
	}
	dead := newSocket()
	dead.retire()
	if err := dead.activate(func() error { t.Fatal("selected parked socket"); return nil }); err != net.ErrClosed {
		t.Fatalf("got %v", err)
	}
	failed := newSocket()
	if err := failed.activate(func() error { return io.EOF }); err != io.EOF || !failed.retire() {
		t.Fatal("failed switch left socket active")
	}
	// Read error arriving while quic-go is accepting a switch: the new path
	// must not become a silent sink once the switch succeeds.
	live := newSocket()
	started := make(chan struct{})
	parked := make(chan bool, 1)
	if err := live.activate(func() error {
		go func() { close(started); parked <- live.retire() }()
		<-started
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if <-parked || live.retired.Load() {
		t.Fatal("parked the active socket")
	}
	live.deactivate()
	if !live.retire() {
		t.Fatal("could not park former path")
	}
}
