package hachimi

import (
	"context"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// Report progress at the receiver: a client Write may only have queued data.
// Snapshot the same counter at every migration, including the return leg.
type uploadPoint struct {
	at    time.Time
	bytes int
}

type uploadMeter struct {
	sync.Mutex
	last   uploadPoint
	maxGap time.Duration
	cuts   []uploadPoint
}

func (m *uploadMeter) Write(p []byte) (int, error) {
	m.Lock()
	defer m.Unlock()
	now := time.Now()
	m.maxGap = max(m.maxGap, now.Sub(m.last.at))
	m.last = uploadPoint{now, m.last.bytes + len(p)}
	return len(p), nil
}

func (m *uploadMeter) cut() {
	m.Lock()
	defer m.Unlock()
	m.cuts = append(m.cuts, uploadPoint{time.Now(), m.last.bytes})
}

func (m *uploadMeter) report(t *testing.T, switches int, rtts []time.Duration) {
	t.Helper()
	m.Lock()
	defer m.Unlock()
	if len(m.cuts) != switches+1 || m.last.bytes != meterSize || len(rtts) == 0 {
		t.Fatalf("switches=%d want %d, received=%d, echoes=%d", len(m.cuts)-1, switches, m.last.bytes, len(rtts))
	}
	p99 := meterP99(rtts)
	t.Logf("received=%d max gap=%v echoes=%d p99=%v max RTT=%v", m.last.bytes, m.maxGap, len(rtts), p99, rtts[len(rtts)-1])
	prev := m.cuts[0]
	for i, next := range append(m.cuts[1:], m.last) {
		if next.bytes <= prev.bytes || !next.at.After(prev.at) {
			t.Fatalf("no progress in leg %d (%d→%d B)", i, prev.bytes, next.bytes)
		}
		t.Logf("leg %d: %d→%d B, %.2f Mbit/s", i, prev.bytes, next.bytes, float64(next.bytes-prev.bytes)*8e-6/next.at.Sub(prev.at).Seconds())
		prev = next
	}
	if m.maxGap >= streamSlowAfter {
		t.Errorf("receiver stalled for %v (limit %v)", m.maxGap, streamSlowAfter)
	}
}

// Count server-side sessions too: a successful echo on a replacement session
// would otherwise look identical to keeping the original one alive.
type migrationHandler struct {
	transferHandler
	sessions atomic.Int32
}

func (h *migrationHandler) NewPacketConnectionEx(ctx context.Context, c N.PacketConn, from, to M.Socksaddr, closeFn N.CloseHandlerFunc) {
	h.sessions.Add(1)
	h.echoHandler.NewPacketConnectionEx(ctx, c, from, to, closeFn)
}

func TestUploadAcrossSwitch(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 for migration measurements")
	}
	for _, scenario := range []string{"slow-fast", "fast-slow", "loss", "return", "failed-candidate"} {
		t.Run(scenario, func(t *testing.T) { runUploadSwitch(t, scenario) })
	}
}

func runUploadSwitch(t *testing.T, scenario string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	mode := testObfsMode{meow: "test"}
	var meter uploadMeter
	handler := &migrationHandler{transferHandler: transferHandler{upload: &meter}}
	server := startTestService(t, ctx, mode, handler, nil)
	d := &probeDialer{Dialer: N.SystemDialer}
	if scenario == "failed-candidate" {
		d.failAfter = 5
	}
	var stage, dropped, packets atomic.Int32
	relay := startRouteRelay(t, server, func(i int) time.Duration {
		// Route 0 is the handshake socket; only subsequent sockets can be
		// re-selected. Degrade the winner after validation, not the scores.
		if i == 0 {
			if scenario == "fast-slow" {
				return 22 * time.Millisecond
			}
			return 35 * time.Millisecond
		}
		s := stage.Load()
		switch scenario {
		case "fast-slow":
			if s > 0 {
				return 70 * time.Millisecond
			}
		case "loss":
			if i == 1 && s > 0 && packets.Add(1)%83 == 0 {
				dropped.Add(1)
				return -1
			}
		case "return":
			// 0 → 1 → 2 → 1. The previous path must be re-probed.
			if (i == 1 && s == 1) || (i == 2 && s >= 2) {
				return 60 * time.Millisecond
			}
		}
		return 5 * time.Millisecond
	}, nil)
	logs := newTestLogger(t)
	client, err := NewClient(ClientOptions{
		Context: ctx, Dialer: d, Logger: logs, ServerAddress: relay,
		MeowPassword: mode.meow, Password: testPassword, TLSConfig: clientTLS(t, ctx),
		PathSelection: PathSelectionOptions{Enabled: true, Candidates: 1, ProbeInterval: 100 * time.Millisecond},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseWithError(io.EOF)
	switched := make(chan struct{}, 8)
	client.onPathSwitch = func() {
		meter.cut()
		stage.Add(1)
		select {
		case switched <- struct{}{}:
		default:
		}
	}
	upload, interactive := meterStream(t, ctx, client, 'U'), meterStream(t, ctx, client, 'E')
	pc, err := client.ListenPacket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	udpEchoOnce(t, pc)
	echoOnce(t, interactive, 64)
	addresses := []string{pc.LocalAddr().String()}
	interval := 15 * time.Millisecond
	want := 1
	if scenario == "return" {
		interval = 24 * time.Millisecond
		want = 3
	}
	meter.Lock()
	meter.last = uploadPoint{at: time.Now()}
	meter.cuts = []uploadPoint{meter.last}
	meter.Unlock()
	done := make(chan error, 1)
	go func() {
		block := make([]byte, 32<<10)
		tick := time.NewTicker(interval)
		defer tick.Stop()
		for range meterSize / len(block) {
			select {
			case <-ctx.Done():
				done <- ctx.Err()
				return
			case <-tick.C:
			}
			if _, err := upload.Write(block); err != nil {
				done <- err
				return
			}
		}
		var ack [1]byte
		_, err := io.ReadFull(upload, ack[:])
		if err == nil && ack[0] != 1 {
			err = io.ErrUnexpectedEOF
		}
		done <- err
	}()
	var rtts []time.Duration
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			meter.report(t, want, rtts)
			if len(addresses) != want+1 || (want == 3 && addresses[1] != addresses[3]) {
				t.Fatalf("unexpected migration sequence: %v", addresses)
			}
			if scenario == "loss" && dropped.Load() == 0 {
				t.Fatal("no packet was dropped")
			}
			if scenario == "failed-candidate" && (d.dials.Load() < 3 || !logs.has("re-drew ", "#1 ")) {
				t.Fatal("failed candidate not replaced")
			}
			udpEchoOnce(t, pc)
			if n := handler.sessions.Load(); n != 1 {
				t.Fatalf("got %d UDP sessions, want 1", n)
			}
			return
		case <-switched:
			addr := pc.LocalAddr().String()
			if addr == addresses[len(addresses)-1] {
				t.Fatal("unchanged path after migration")
			}
			addresses = append(addresses, addr)
			udpEchoOnce(t, pc)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
			rtts = append(rtts, echoOnce(t, interactive, 64))
		}
	}
}
