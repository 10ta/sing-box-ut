package reroute

import (
	"context"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

func TestResultOf(t *testing.T) {
	delays := []uint16{1000, 100, 900, 200, 800, 300, 700, 400, 600, 500}
	result := ResultOf(delays, 0)
	if result.Samples != 10 || result.Failures != 0 || !result.Usable() {
		t.Fatalf("samples %d failures %d", result.Samples, result.Failures)
	}
	if result.Median != 500 || result.P90 != 900 {
		t.Fatalf("median %d p90 %d, want 500 and 900", result.Median, result.P90)
	}
	if delays[0] != 1000 {
		t.Fatal("ResultOf sorted its argument")
	}
	if score := result.Score(1000); score != 900 {
		t.Fatalf("score %d, want 900", score)
	}

	lossy := ResultOf([]uint16{100, 300, 120, 110, 130, 115, 125, 105, 140}, 1)
	if lossy.Samples != 10 || lossy.Failures != 1 {
		t.Fatalf("samples %d failures %d", lossy.Samples, lossy.Failures)
	}
	if lossy.Median != 120 || lossy.P90 != 300 {
		t.Fatalf("median %d p90 %d", lossy.Median, lossy.P90)
	}
	if score := lossy.Score(1000); score != 300+100 {
		t.Fatalf("score %d, want 300 + 10%% of 1000", score)
	}

	dead := ResultOf(nil, 3)
	if dead.Usable() || dead.Median != 0 || dead.Score(1000) != math.MaxUint32 {
		t.Fatalf("all failed: %+v, score %d", dead, dead.Score(1000))
	}

	single := ResultOf([]uint16{42}, 0)
	if single.Median != 42 || single.P90 != 42 {
		t.Fatalf("one sample: median %d p90 %d", single.Median, single.P90)
	}
}

func usable(score uint16) Result {
	return Result{Samples: 6, P90: score}
}

func TestChoose(t *testing.T) {
	failed := Result{Samples: 6, Failures: 6}
	cases := []struct {
		name       string
		current    Result
		candidates []Result
		want       int
	}{
		{"no candidates", usable(300), nil, -1},
		{"all candidates failed", usable(300), []Result{failed, failed}, -1},
		{"clearly better", usable(300), []Result{usable(290), usable(200)}, 1},
		{"within the relative margin", usable(300), []Result{usable(260)}, -1},
		{"within the absolute margin", usable(100), []Result{usable(75)}, -1},
		{"just past both margins", usable(100), []Result{usable(69)}, 0},
		{"current failed, any usable wins", failed, []Result{failed, usable(900)}, 1},
		{"nothing usable", failed, []Result{failed}, -1},
	}
	for _, c := range cases {
		if got := Choose(c.current, c.candidates, DefaultMargin); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

type countingDialer struct {
	dials atomic.Int32
}

func (d *countingDialer) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	d.dials.Add(1)
	return N.SystemDialer.DialContext(ctx, network, destination)
}

func (d *countingDialer) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	return N.SystemDialer.ListenPacket(ctx, destination)
}

func TestSamplerWarmsUpOnce(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(3 * time.Millisecond) // urltest reports whole ms
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	dialer := &countingDialer{}
	result, ok := NewSampler(server.URL, 4)(context.Background(), dialer)
	if !ok {
		t.Fatal("not measured")
	}
	if result.Samples != 4 || result.Failures != 0 || !result.Usable() {
		t.Fatalf("result %+v", result)
	}
	if result.Median == 0 || result.Score(DefaultLossPenalty) != uint32(result.P90) {
		t.Fatalf("result %+v", result)
	}
	if dials := dialer.dials.Load(); dials < 5 {
		t.Fatalf("%d dials, want 4 samples and 1 warm-up", dials)
	}
}

// idleCloser is an outbound no route uses: it has a connection from the first
// dial until one without keep.
type idleCloser struct {
	adapter.Outbound
	open   atomic.Bool
	opened atomic.Int32
	closed atomic.Int32 // by CloseIdleConnections
}

func (d *idleCloser) MultiplexEnabled() bool      { return true }
func (d *idleCloser) SetKeepIdleConnections(bool) {}

func (d *idleCloser) CloseIdleConnections() {
	d.open.Store(false)
	d.closed.Add(1)
}

func (d *idleCloser) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	if !d.open.Swap(true) {
		d.opened.Add(1)
	}
	if !adapter.KeepSessionFromContext(ctx) {
		d.open.Store(false)
	}
	return N.SystemDialer.DialContext(ctx, network, destination)
}

func TestMeasureKeepsOneConnection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	dialer := &idleCloser{}
	result, ok := Measure(context.Background(), server.URL, dialer, 6)
	if !ok || result.Samples != 6 || result.Failures != 0 {
		t.Fatalf("result %+v ok %v", result, ok)
	}
	if opened := dialer.opened.Load(); opened != 1 {
		t.Errorf("%d connections for 6 samples", opened)
	}
	if dialer.open.Load() {
		t.Error("the last sample did not let go of the connection")
	}
}

func TestMeasureLetsGoWhenCutShort(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 3 { // the second sample: each takes two requests
			cancel()
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	dialer := &idleCloser{}
	if _, ok := Measure(ctx, server.URL, dialer, 6); ok {
		t.Fatal("a cancelled measurement reported a result")
	}
	for range 100 {
		if dialer.closed.Load() == 1 && !dialer.open.Load() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the connection was left open")
}

func TestSamplerStopsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := NewSampler("http://127.0.0.1:9/", 3)(ctx, &countingDialer{}); ok {
		t.Fatal("a cancelled measurement reported a result")
	}
}

func TestFromConnection(t *testing.T) {
	if FromConnection(context.Background()) {
		t.Fatal("a test dial counted as a connection")
	}
	ctx := adapter.WithContext(context.Background(), &adapter.InboundContext{Inbound: "mixed-in"})
	if !FromConnection(ctx) {
		t.Fatal("a proxied connection was not counted")
	}
}

func TestStoreLoad(t *testing.T) {
	if _, loaded := Load("reroute-test-none"); loaded {
		t.Fatal("loaded a report never stored")
	}
	Store("reroute-test", Report{Chosen: 1, Switches: 2})
	report, loaded := Load("reroute-test")
	if !loaded || report.Chosen != 1 || report.Switches != 2 {
		t.Fatalf("report %+v loaded %v", report, loaded)
	}
}
