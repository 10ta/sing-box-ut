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
	result := resultOf([]uint16{100, 300, 120, 110, 130, 115, 125, 105, 140}, 1, 1000)
	if result.Samples != 10 || result.Failures != 1 {
		t.Fatalf("samples %d failures %d", result.Samples, result.Failures)
	}
	if result.Median != 120 || result.P90 != 300 {
		t.Fatalf("median %d p90 %d", result.Median, result.P90)
	}
	if result.Score != 300+100 {
		t.Fatalf("score %d", result.Score)
	}
	failed := resultOf(nil, 3, 1000)
	if failed.Usable() || failed.Score != math.MaxUint32 {
		t.Fatalf("all failed: %+v", failed)
	}
}

func usable(score uint32) Result {
	return Result{Samples: 6, Score: score}
}

func TestChoose(t *testing.T) {
	failed := Result{Samples: 6, Failures: 6, Score: math.MaxUint32}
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
	result, ok := NewSampler(server.URL, 4, 0)(context.Background(), dialer)
	if !ok {
		t.Fatal("not measured")
	}
	if result.Samples != 4 || result.Failures != 0 || !result.Usable() {
		t.Fatalf("result %+v", result)
	}
	if result.Median == 0 || result.Score != uint32(result.P90) {
		t.Fatalf("result %+v", result)
	}
	if dials := dialer.dials.Load(); dials < 5 {
		t.Fatalf("%d dials, want 4 samples and 1 warm-up", dials)
	}
}

func TestSamplerStopsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := NewSampler("http://127.0.0.1:9/", 3, 0)(ctx, &countingDialer{}); ok {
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
