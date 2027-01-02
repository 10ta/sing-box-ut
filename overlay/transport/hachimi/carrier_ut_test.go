package hachimi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

func TestCarrierIsolation(t *testing.T) {
	c := &Client{meowPassword: fecMode.meow}
	c.congestion.Limiter = congestion.NewRateLimiter(1000000)
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	if plain, fec := c.wrapCarrier(left); plain != left || fec != nil {
		t.Fatal("changed the concrete socket without FEC")
	}
	c.meowFEC = true
	var previous *fecClientConn
	for range 2 {
		udp, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9})
		if err != nil {
			t.Fatal(err)
		}
		wrapped, fec := c.wrapCarrier(udp)
		t.Cleanup(func() { wrapped.Close() })
		if fec == nil || wrapped != fec || fec.limiter != c.congestion.Limiter || c.packetCodec() != nil {
			t.Fatal("FEC not attached once with the correct limiter")
		}
		if previous != nil && (previous == fec || previous.codec == fec.codec || previous.sender == fec.sender) {
			t.Fatal("shared per-path state")
		}
		previous = fec
		if wrapped.Close() != nil {
			t.Fatal("close")
		}
		_ = wrapped.Close() // again: must not panic
	}
}

// carrierDialer knows every socket it opened.
type carrierDialer struct {
	N.Dialer
	failAfter int // dials that succeed; 0: all

	access   sync.Mutex
	remotes  []M.Socksaddr
	contexts []context.Context
	open     int
}

type countedCarrier struct {
	net.Conn
	once   sync.Once
	dialer *carrierDialer
}

func (d *carrierDialer) DialContext(ctx context.Context, network string, remote M.Socksaddr) (net.Conn, error) {
	d.access.Lock()
	defer d.access.Unlock()
	d.remotes, d.contexts = append(d.remotes, remote), append(d.contexts, ctx)
	if d.failAfter > 0 && len(d.remotes) > d.failAfter {
		return nil, errors.New("no more sockets")
	}
	conn, err := d.Dialer.DialContext(ctx, network, remote)
	if err != nil {
		return nil, err
	}
	d.open++
	return &countedCarrier{Conn: conn, dialer: d}, nil
}

func (c *countedCarrier) Upstream() any { return c.Conn }

func (c *countedCarrier) Close() error {
	c.once.Do(func() {
		c.dialer.access.Lock()
		c.dialer.open--
		c.dialer.access.Unlock()
	})
	return c.Conn.Close()
}

func (d *carrierDialer) dials() int {
	d.access.Lock()
	defer d.access.Unlock()
	return len(d.remotes)
}

func (d *carrierDialer) allClosed() bool {
	d.access.Lock()
	defer d.access.Unlock()
	return d.open == 0
}

// candidates counts the sockets that belong to an open connection instead of
// its handshake, and reports a server that is not remote.
func (d *carrierDialer) candidates(conn *clientQUICConnection, remote M.Socksaddr) (n int, astray bool) {
	d.access.Lock()
	defer d.access.Unlock()
	for i, ctx := range d.contexts {
		if ctx == conn.quicConn.Context() {
			n++
		}
		astray = astray || d.remotes[i].Unwrap() != remote.Unwrap()
	}
	return
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !condition(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never: ", what)
		}
	}
}

func newCarrierClient(t *testing.T, ctx context.Context, upload, download *carrierDialer, a, b M.Socksaddr, ports int) *Client {
	t.Helper()
	c, err := NewClient(ClientOptions{
		Context: ctx, Logger: newTestLogger(t), Trace: true, Dialer: upload, ServerAddress: a,
		Password: testPassword, MeowPassword: fecMode.meow, MeowFEC: true, TLSConfig: clientTLS(t, ctx),
		PathSelection: PathSelectionOptions{Enabled: true, Candidates: 1, ProbeInterval: 100 * time.Millisecond},
		ChromeParrot:  true, HandshakePorts: ports,
		Download:   &DownloadOptions{Dialer: download, ServerAddress: b},
		Congestion: congestion.Options{Limiter: congestion.NewRateLimiter(12500000)},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.CloseWithError(io.EOF) })
	return c
}

// Both connections really open candidates, each with its own dialer to its own
// server, and none of the sockets outlives the pair, nor do those of ports that
// lost the race.
func TestSplitCarrierPaths(t *testing.T) {
	for _, ports := range []int{1, 3} {
		t.Run(fmt.Sprint(ports, " ports"), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			a, b := startService(t, ctx, fecMode), startService(t, ctx, fecMode)
			upload, download := &carrierDialer{Dialer: N.SystemDialer}, &carrierDialer{Dialer: N.SystemDialer}
			c := newCarrierClient(t, ctx, upload, download, a, b, ports)
			checkEcho(t, ctx, c)
			up, down := currentPair(t, c)
			if up.activity == nil || down.activity == nil || up.activity == down.activity {
				t.Fatal("independent path activity missing")
			}
			u, d := fecStatsOf(up.rawConn), fecStatsOf(down.rawConn)
			if u == nil || d == nil || u == d || u.SourcesSent.Load() == 0 || d.SourcesReceived.Load() == 0 {
				t.Fatal("expected distinct active FEC state on the two legs")
			}
			for _, leg := range []struct {
				name   string
				dialer *carrierDialer
				conn   *clientQUICConnection
				remote M.Socksaddr
			}{{"up", upload, up, a}, {"down", download, down, b}} {
				waitFor(t, leg.name+": a candidate", func() bool { n, _ := leg.dialer.candidates(leg.conn, leg.remote); return n > 0 })
				if _, astray := leg.dialer.candidates(leg.conn, leg.remote); astray {
					t.Fatalf("%s: a socket to another server than %v", leg.name, leg.remote)
				}
			}
			c.CloseWithError(io.EOF)
			c.CloseWithError(io.EOF)
			up.closeWithError(io.EOF)
			for _, dialer := range []*carrierDialer{upload, download} {
				waitFor(t, "all sockets closed", dialer.allClosed)
			}
		})
	}
}

// Only the connection whose path is slow moves. The stream and the UDP session
// stay, and the new path counts from nothing. The routes are long: 15 % of them
// is more than a busy machine adds to one alone.
func TestSplitCarrierSwitch(t *testing.T) {
	for _, slow := range []string{splitUpload, splitDownload} {
		t.Run(slow, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			server := startService(t, ctx, fecMode)
			relay := func(direction string) M.Socksaddr {
				return startRouteRelay(t, server, func(index int) time.Duration {
					if index == 0 && direction == slow {
						return 250 * time.Millisecond
					}
					return 150 * time.Millisecond
				}, nil)
			}
			upload, download := &carrierDialer{Dialer: N.SystemDialer}, &carrierDialer{Dialer: N.SystemDialer}
			c := newCarrierClient(t, ctx, upload, download, relay(splitUpload), relay(splitDownload), 1)
			moved := map[string]chan struct{}{splitUpload: make(chan struct{}, 16), splitDownload: make(chan struct{}, 16)}
			c.onPathSwitch = func() { moved[splitUpload] <- struct{}{} }
			c.download.onPathSwitch = func() { moved[splitDownload] <- struct{}{} }
			conn, err := c.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			packets, err := c.ListenPacket(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer packets.Close()
			udpEchoOnce(t, packets)
			up, down := currentPair(t, c)
			mover, other := up, down
			stayed := moved[splitDownload]
			if slow == splitDownload {
				mover, other, stayed = down, up, moved[splitUpload]
			}
			first := mover.watch.fecPath.Load()
			for waiting := true; waiting; {
				select {
				case <-moved[slow]:
					waiting = false
				case <-ctx.Done():
					t.Fatal("no switch")
				default:
					echoOnce(t, conn, 1024)
				}
			}
			echoOnce(t, conn, 256<<10)
			udpEchoOnce(t, packets)
			if len(stayed) != 0 {
				t.Fatal("the other connection moved too")
			}
			if again, _ := currentPair(t, c); again != up || !up.active() || !other.active() {
				t.Fatal("a new pair")
			}
			second := mover.watch.fecPath.Load()
			if first == nil || second == nil || first.stats == second.stats {
				t.Fatal("the new path shares the counters of the old one")
			}
			if second.stats.SourcesSent.Load()+second.stats.SourcesReceived.Load() == 0 {
				t.Fatal("no FEC on the new path")
			}
		})
	}
}

// Without sockets for candidates a connection goes on with the one it has.
func TestSplitCarrierCandidateFails(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a, b := startService(t, ctx, fecMode), startService(t, ctx, fecMode)
	upload, download := &carrierDialer{Dialer: N.SystemDialer}, &carrierDialer{Dialer: N.SystemDialer, failAfter: 1}
	c := newCarrierClient(t, ctx, upload, download, a, b, 1)
	checkEcho(t, ctx, c)
	waitFor(t, "the failed candidate", func() bool { return download.dials() > 1 })
	checkEcho(t, ctx, c)
	c.CloseWithError(io.EOF)
	for _, dialer := range []*carrierDialer{upload, download} {
		waitFor(t, "all sockets closed", dialer.allClosed)
	}
}

type stuckDialer struct {
	N.Dialer
	started, ended chan struct{}
}

func (d *stuckDialer) DialContext(ctx context.Context, _ string, _ M.Socksaddr) (net.Conn, error) {
	close(d.started)
	<-ctx.Done()
	close(d.ended)
	return nil, ctx.Err()
}

// Closing the client ends a first dial that hangs, and the other one with it.
func TestSplitCarrierCancel(t *testing.T) {
	server := startService(t, t.Context(), fecMode)
	upload := &carrierDialer{Dialer: N.SystemDialer}
	stuck := &stuckDialer{N.SystemDialer, make(chan struct{}), make(chan struct{})}
	c, err := NewClient(ClientOptions{
		Context: t.Context(), Dialer: upload, ServerAddress: server, Password: testPassword,
		MeowPassword: fecMode.meow, MeowFEC: true, TLSConfig: clientTLS(t, t.Context()),
		Download: &DownloadOptions{Dialer: stuck, ServerAddress: server},
	})
	if err != nil {
		t.Fatal(err)
	}
	closed := errors.New("closed by the test")
	go func() {
		<-stuck.started
		c.CloseWithError(closed)
	}()
	if _, err = c.DialConn(t.Context(), M.ParseSocksaddr("echo.test:80")); !errors.Is(err, closed) {
		t.Fatal(err)
	}
	select {
	case <-stuck.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the dial goes on")
	}
	waitFor(t, "the other socket closed", upload.allClosed)
}
