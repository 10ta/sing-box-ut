package hysteria2

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/reroute"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-quic/hysteria2"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/json/badoption"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

type fakeRerouteClientUT struct {
	score  uint32          // what the fake sampler (URL tests) measures for this client
	probed *reroute.Result // what the fake probe measures; nil: no probe came back

	access  sync.Mutex
	keep    []bool
	closed  error
	dials   int
	packets int
}

func (c *fakeRerouteClientUT) DialConn(ctx context.Context, destination M.Socksaddr) (net.Conn, error) {
	c.access.Lock()
	defer c.access.Unlock()
	c.dials++
	return nil, E.New("fake")
}

func (c *fakeRerouteClientUT) ListenPacket(ctx context.Context) (net.PacketConn, error) {
	c.access.Lock()
	defer c.access.Unlock()
	c.packets++
	return nil, E.New("fake")
}

func (c *fakeRerouteClientUT) CloseWithError(err error) error {
	c.access.Lock()
	defer c.access.Unlock()
	c.closed = err
	return nil
}

func (c *fakeRerouteClientUT) SetKeepIdleConnections(keep bool) {
	c.access.Lock()
	defer c.access.Unlock()
	c.keep = append(c.keep, keep)
}

func (c *fakeRerouteClientUT) CloseIdleConnections() {}

func (c *fakeRerouteClientUT) lastKeep() (bool, bool) {
	c.access.Lock()
	defer c.access.Unlock()
	if len(c.keep) == 0 {
		return false, false
	}
	return c.keep[len(c.keep)-1], true
}

func (c *fakeRerouteClientUT) closedWith() error {
	c.access.Lock()
	defer c.access.Unlock()
	return c.closed
}

func newTestRerouteUT(t *testing.T, current *fakeRerouteClientUT, fresh ...*fakeRerouteClientUT) *rerouteUT {
	t.Helper()
	r, err := newRerouteUT(context.Background(), log.NewNOPFactory().NewLogger("test"), "test-reroute", option.Hysteria2OutboundOptions{
		UTReroute: &option.UTRerouteOptions{Candidates: len(fresh)},
	}, hysteria2.ClientOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.current = current
	r.probe = probe()
	next := 0
	var access sync.Mutex
	r.newClient = func() (rerouteClientUT, error) {
		access.Lock()
		defer access.Unlock()
		if next >= len(fresh) {
			return nil, E.New("no more fake clients")
		}
		next++
		return fresh[next-1], nil
	}
	t.Cleanup(func() { r.close() })
	return r
}

// sampler scores each fake client as its score says; 0 is every sample failed.
func sampler() reroute.Sampler {
	return func(ctx context.Context, dialer N.Dialer) (reroute.Result, bool) {
		client := dialer.(rerouteDialerUT).client.(*fakeRerouteClientUT)
		if client.score == 0 {
			return reroute.Result{Samples: 4, Failures: 4}, true
		}
		return reroute.Result{Samples: 4, Median: uint16(client.score), P90: uint16(client.score), Score: client.score}, true
	}
}

// probe measures each fake client as its probed says; without it every
// probe is lost, which makes the check fall back to the sampler, as with a
// server that has UDP off.
func probe() reroute.Sampler {
	return func(ctx context.Context, dialer N.Dialer) (reroute.Result, bool) {
		client := dialer.(rerouteDialerUT).client.(*fakeRerouteClientUT)
		if client.probed == nil {
			return reroute.Result{Samples: 60, Failures: 60}, true
		}
		return *client.probed, true
	}
}

func probed(failures int, p90 uint16) *reroute.Result {
	return &reroute.Result{Samples: 60, Failures: failures, Median: p90, P90: p90, Score: uint32(p90) + uint32(failures*1000/60)}
}

// The probes decide, not URL tests: a route that loses 15 % of its packets
// gives way to a lossless one with a longer round trip, though URL tests
// (whose losses QUIC retransmits) found it the faster one.
func TestRerouteProbesPreferLowLoss(t *testing.T) {
	current := &fakeRerouteClientUT{score: 200, probed: probed(9, 210)}
	lossless := &fakeRerouteClientUT{score: 260, probed: probed(0, 240)}
	r := newTestRerouteUT(t, current, lossless)
	report, ok := r.CheckRoutesUT(context.Background(), sampler(), true)
	if !ok || report.Chosen != 0 {
		t.Fatalf("report %+v ok %v", report, ok)
	}
	if report.Current.Failures != 9 || report.Current.Samples != 60 {
		t.Fatalf("the report does not carry the probes: %+v", report.Current)
	}
	if r.client() != lossless {
		t.Fatal("stayed on the lossy route")
	}
}

// Probes that come back on the route in use only are no reason to fall back
// to URL tests: the fresh routes lost them.
func TestRerouteProbesLostOnFreshRoutesOnly(t *testing.T) {
	current := &fakeRerouteClientUT{score: 300, probed: probed(0, 200)}
	fresh := &fakeRerouteClientUT{score: 100}
	r := newTestRerouteUT(t, current, fresh)
	report, ok := r.CheckRoutesUT(context.Background(), sampler(), true)
	if !ok || report.Chosen != -1 || report.Candidates[0].Usable() {
		t.Fatalf("report %+v ok %v", report, ok)
	}
	if r.client() != current {
		t.Fatal("moved to a route whose probes were all lost")
	}
}

func TestRerouteSwitchesToBetterRoute(t *testing.T) {
	current := &fakeRerouteClientUT{score: 300}
	worse := &fakeRerouteClientUT{score: 320}
	better := &fakeRerouteClientUT{score: 150}
	r := newTestRerouteUT(t, current, worse, better)
	r.setKeepIdle(true)

	report, ok := r.CheckRoutesUT(context.Background(), sampler(), true)
	if !ok || report.Chosen != 1 || report.Switches != 1 {
		t.Fatalf("report %+v ok %v", report, ok)
	}
	if r.client() != better {
		t.Fatal("new connections do not take the better route")
	}
	if worse.closedWith() == nil {
		t.Fatal("the candidate not chosen was left open")
	}
	if better.closedWith() != nil || current.closedWith() != nil {
		t.Fatal("the chosen route or the draining one was closed")
	}
	if keep, _ := current.lastKeep(); keep {
		t.Fatal("the old route keeps its idle connection")
	}
	if keep, set := better.lastKeep(); !set || !keep {
		t.Fatal("the new route does not take the router's keep setting")
	}
	stored, loaded := reroute.Load("test-reroute")
	if !loaded || stored.Chosen != 1 {
		t.Fatalf("stored %+v loaded %v", stored, loaded)
	}

	r.retire(current)
	if current.closedWith() == nil {
		t.Fatal("a drained route was not closed")
	}
}

func TestRerouteKeepsRouteWithinMargin(t *testing.T) {
	current := &fakeRerouteClientUT{score: 300}
	near := &fakeRerouteClientUT{score: 270}
	r := newTestRerouteUT(t, current, near)
	r.setKeepIdle(false)

	report, ok := r.CheckRoutesUT(context.Background(), sampler(), true)
	if !ok || report.Chosen != -1 {
		t.Fatalf("report %+v ok %v", report, ok)
	}
	if r.client() != current {
		t.Fatal("moved within the margin")
	}
	if near.closedWith() == nil {
		t.Fatal("the candidate was left open")
	}
	if keep, _ := current.lastKeep(); keep {
		t.Fatal("the route in use did not get the router's keep setting back")
	}
}

func TestRerouteLeavesFailedRoute(t *testing.T) {
	current := &fakeRerouteClientUT{score: 0}
	fresh := &fakeRerouteClientUT{score: 900}
	r := newTestRerouteUT(t, current, fresh)
	if report, ok := r.CheckRoutesUT(context.Background(), sampler(), true); !ok || report.Chosen != 0 {
		t.Fatalf("report %+v ok %v", report, ok)
	}
	if r.client() != fresh {
		t.Fatal("stayed on a route whose every sample failed")
	}
}

func TestRerouteTimedCheckNeedsUse(t *testing.T) {
	current := &fakeRerouteClientUT{score: 300}
	r := newTestRerouteUT(t, current, &fakeRerouteClientUT{score: 100})
	if _, ok := r.CheckRoutesUT(context.Background(), sampler(), false); ok {
		t.Fatal("a timed check ran on an outbound nothing used")
	}
	// A URL test's dial carries no inbound and does not count as use.
	r.dialConn(context.Background(), M.ParseSocksaddr("example.com:80"))
	if _, ok := r.CheckRoutesUT(context.Background(), sampler(), false); ok {
		t.Fatal("a test dial counted as use")
	}
	ctx := adapter.WithContext(context.Background(), &adapter.InboundContext{Inbound: "mixed-in"})
	r.dialConn(ctx, M.ParseSocksaddr("example.com:80"))
	if _, ok := r.CheckRoutesUT(context.Background(), sampler(), false); !ok {
		t.Fatal("a timed check did not run after use")
	}
	if _, ok := r.CheckRoutesUT(context.Background(), sampler(), false); ok {
		t.Fatal("a second timed check ran within the interval")
	}
}

func TestRerouteCloseClosesEverything(t *testing.T) {
	current := &fakeRerouteClientUT{score: 300}
	better := &fakeRerouteClientUT{score: 100}
	r := newTestRerouteUT(t, current, better)
	if _, ok := r.CheckRoutesUT(context.Background(), sampler(), true); !ok {
		t.Fatal("no check")
	}
	r.close()
	if current.closedWith() == nil || better.closedWith() == nil {
		t.Fatal("close left a client open")
	}
	if _, ok := r.CheckRoutesUT(context.Background(), sampler(), true); ok {
		t.Fatal("a check ran after close")
	}
}

func TestRerouteOptions(t *testing.T) {
	ctx := context.Background()
	logger := log.NewNOPFactory().NewLogger("test")
	if r, err := newRerouteUT(ctx, logger, "t", option.Hysteria2OutboundOptions{}, hysteria2.ClientOptions{}, nil); r != nil || err != nil {
		t.Fatal("ut_reroute unset is not upstream's outbound")
	}
	bad := []option.UTRerouteOptions{
		{Candidates: 5},
		{Samples: 51},
		{Interval: badoption.Duration(30 * time.Second)},
		{Probes: 10},
		{Probes: 201},
		{Probe: "dns.google:53"},
	}
	for _, options := range bad {
		if _, err := newRerouteUT(ctx, logger, "t", option.Hysteria2OutboundOptions{UTReroute: &options}, hysteria2.ClientOptions{}, nil); err == nil {
			t.Errorf("accepted %+v", options)
		}
	}
	if _, err := newRerouteUT(ctx, logger, "t", option.Hysteria2OutboundOptions{
		UTReroute: &option.UTRerouteOptions{},
		Realm:     &option.Hysteria2Realm{},
	}, hysteria2.ClientOptions{}, nil); err == nil {
		t.Error("accepted ut_reroute with realm")
	}
}
