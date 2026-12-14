package group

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
	"github.com/sagernet/sing-box/common/urltest"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// flakyOutboundUT dials the test server, except for the dials listed in
// fail (counted from 1), which fail at once.
type flakyOutboundUT struct {
	tag    string
	server string
	fail   map[int64]bool
	dials  atomic.Int64
}

func (o *flakyOutboundUT) Type() string           { return "fake" }
func (o *flakyOutboundUT) Tag() string            { return o.tag }
func (o *flakyOutboundUT) Network() []string      { return []string{N.NetworkTCP, N.NetworkUDP} }
func (o *flakyOutboundUT) Dependencies() []string { return nil }

func (o *flakyOutboundUT) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	if o.fail[o.dials.Add(1)] {
		return nil, net.ErrClosed
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", o.server)
}

func (o *flakyOutboundUT) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	return nil, net.ErrClosed
}

func TestQualityOfUT(t *testing.T) {
	delays := []uint16{1000, 100, 900, 200, 800, 300, 700, 400, 600, 500}
	quality := qualityOfUT(delays, 0)
	if quality.Samples != 10 || quality.Failures != 0 {
		t.Fatalf("samples %d failures %d", quality.Samples, quality.Failures)
	}
	if quality.Median != 500 || quality.P90 != 900 {
		t.Fatalf("median %d p90 %d, want 500 and 900", quality.Median, quality.P90)
	}
	if delays[0] != 1000 {
		t.Fatal("qualityOfUT sorted its argument")
	}
	if score := quality.Score(1000); score != 900 {
		t.Fatalf("score %d, want 900", score)
	}

	lossy := qualityOfUT([]uint16{100, 100, 100, 100, 100, 100, 100, 100}, 2)
	if lossy.Samples != 10 || lossy.Failures != 2 {
		t.Fatalf("samples %d failures %d", lossy.Samples, lossy.Failures)
	}
	if score := lossy.Score(1000); score != 300 {
		t.Fatalf("score %d, want 100 + 20%% of 1000", score)
	}

	dead := qualityOfUT(nil, 5)
	if dead.Median != 0 || dead.Score(1000) != math.MaxUint32 {
		t.Fatalf("all failed: median %d score %d", dead.Median, dead.Score(1000))
	}

	single := qualityOfUT([]uint16{42}, 0)
	if single.Median != 42 || single.P90 != 42 {
		t.Fatalf("one sample: median %d p90 %d", single.Median, single.P90)
	}
}

func TestQualityTestUTCountsFailures(t *testing.T) {
	// The delay keeps every sample at 1 ms or more: on loopback a request
	// takes under a millisecond, and urltest reports whole milliseconds.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(3 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	detour := &flakyOutboundUT{tag: "flaky", server: server.Listener.Addr().String(), fail: map[int64]bool{2: true, 5: true, 9: true}}
	quality, ok := qualityTestUT(context.Background(), server.URL, detour, 10)
	if !ok {
		t.Fatal("test reported as interrupted")
	}
	if quality.Samples != 10 || quality.Failures != 3 {
		t.Fatalf("samples %d failures %d, want 10 and 3", quality.Samples, quality.Failures)
	}
	if quality.Median == 0 || quality.P90 < quality.Median {
		t.Fatalf("median %d p90 %d", quality.Median, quality.P90)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := qualityTestUT(ctx, server.URL, detour, 3); ok {
		t.Fatal("a canceled test was reported complete")
	}
}

func TestStoreQualityUTUpdatesHistory(t *testing.T) {
	history := urltest.NewHistoryStorage()
	logger := log.NewNOPFactory().Logger()
	storeQualityUT(history, logger, "store-ok", qualityOfUT([]uint16{100, 200, 300}, 1))
	stored := history.LoadURLTestHistory("store-ok")
	if stored == nil || stored.Delay != 200 {
		t.Fatalf("history %+v, want the median 200", stored)
	}
	history.StoreURLTestHistory("store-dead", &adapter.URLTestHistory{Time: time.Now(), Delay: 1})
	storeQualityUT(history, logger, "store-dead", qualityOfUT(nil, 4))
	if history.LoadURLTestHistory("store-dead") != nil {
		t.Fatal("a member whose every sample failed kept its history")
	}
	quality, degraded, loaded := LoadQualityUT("store-dead")
	if !loaded || !degraded || quality.Failures != 4 {
		t.Fatalf("record %+v degraded %v loaded %v", quality, degraded, loaded)
	}
}

func newQualityGroupUT(outbounds ...adapter.Outbound) *URLTestGroup {
	return &URLTestGroup{
		outbounds: outbounds,
		history:   urltest.NewHistoryStorage(),
		tolerance: 50,
		ut:        &urlTestQualityUT{samples: 10, lossPenalty: 1000, degradeLoss: 20},
	}
}

func qualityWithLossUT(p90 uint16, failures int) QualityUT {
	delays := make([]uint16, 10-failures)
	for i := range delays {
		delays[i] = p90
	}
	return qualityOfUT(delays, failures)
}

func TestSelectUTByScore(t *testing.T) {
	a := &flakyOutboundUT{tag: "select-a"}
	b := &flakyOutboundUT{tag: "select-b"}
	c := &flakyOutboundUT{tag: "select-c"}
	group := newQualityGroupUT(a, b, c)
	storeQualityRecordUT("select-a", qualityWithLossUT(100, 0)) // 100
	storeQualityRecordUT("select-b", qualityWithLossUT(80, 0))  // 80
	storeQualityRecordUT("select-c", qualityWithLossUT(20, 1))  // 20 + 100

	selected, ok := group.Select(N.NetworkTCP)
	if !ok || selected != b {
		t.Fatalf("selected %v, want select-b (lowest score)", selected)
	}

	group.selectedOutboundTCP.Store(a)
	if selected, _ := group.Select(N.NetworkTCP); selected != a {
		t.Fatalf("switched to %v although select-b beats select-a by less than the tolerance", selected.Tag())
	}

	storeQualityRecordUT("select-a", qualityWithLossUT(300, 0))
	if selected, _ := group.Select(N.NetworkTCP); selected != b {
		t.Fatalf("kept %v although select-b is better by more than the tolerance", selected.Tag())
	}
}

func TestSelectUTLeavesOutDegraded(t *testing.T) {
	a := &flakyOutboundUT{tag: "degrade-a"}
	b := &flakyOutboundUT{tag: "degrade-b"}
	group := newQualityGroupUT(a, b)
	storeQualityRecordUT("degrade-a", qualityWithLossUT(300, 0))
	storeQualityRecordUT("degrade-b", qualityWithLossUT(50, 3)) // 30% lost: 350, still usable once
	group.selectedOutboundTCP.Store(b)

	if selected, _ := group.Select(N.NetworkTCP); selected != b {
		t.Fatalf("left degrade-b after one bad check: %v", selected.Tag())
	}
	storeQualityRecordUT("degrade-b", qualityWithLossUT(50, 3)) // second bad check in a row
	if selected, _ := group.Select(N.NetworkTCP); selected != a {
		t.Fatalf("kept %v after two checks over degrade_loss", selected.Tag())
	}
	storeQualityRecordUT("degrade-b", qualityWithLossUT(50, 0))
	storeQualityRecordUT("degrade-b", qualityWithLossUT(50, 0))
	group.selectedOutboundTCP.Store(a)
	if selected, _ := group.Select(N.NetworkTCP); selected != b {
		t.Fatalf("did not return to degrade-b once it recovered: %v", selected.Tag())
	}

	storeQualityRecordUT("degrade-b", qualityWithLossUT(50, 10)) // every sample failed: out at once
	if selected, _ := group.Select(N.NetworkTCP); selected != a {
		t.Fatalf("kept %v although every sample of its last check failed", selected.Tag())
	}
}

func TestSelectUTFallsBackToDelay(t *testing.T) {
	a := &flakyOutboundUT{tag: "fallback-a"}
	b := &flakyOutboundUT{tag: "fallback-b"}
	group := newQualityGroupUT(a, b)
	if selected, ok := group.Select(N.NetworkTCP); ok || selected != a {
		t.Fatalf("untested group: %v %v, want the first member and false", selected, ok)
	}
	group.history.StoreURLTestHistory("fallback-b", &adapter.URLTestHistory{Time: time.Now(), Delay: 10})
	if selected, ok := group.Select(N.NetworkTCP); !ok || selected != b {
		t.Fatalf("selected %v, want the member with a plain delay", selected)
	}
}

func TestNewURLTestQualityUT(t *testing.T) {
	quality, err := newURLTestQualityUT(nil)
	if quality != nil || err != nil {
		t.Fatal("no options must mean no quality tests")
	}
	quality, err = newURLTestQualityUTFrom(0, 0, 0)
	if err != nil || quality.samples != defaultQualitySamplesUT || quality.lossPenalty != defaultQualityLossPenaltyUT || quality.degradeLoss != defaultQualityDegradeLossUT {
		t.Fatalf("defaults: %+v %v", quality, err)
	}
	if _, err = newURLTestQualityUTFrom(MaxQualitySamplesUT+1, 0, 0); err == nil {
		t.Fatal("accepted too many samples")
	}
	if _, err = newURLTestQualityUTFrom(5, 0, 101); err == nil {
		t.Fatal("accepted degrade_loss over 100")
	}
}

func newURLTestQualityUTFrom(samples int, lossPenalty uint16, degradeLoss uint8) (*urlTestQualityUT, error) {
	return newURLTestQualityUT(&option.UTQualityOptions{Samples: samples, LossPenalty: lossPenalty, DegradeLoss: degradeLoss})
}
