package hachimi

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/transport/hachimi/fec"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// The rule by itself, without sockets and timers: a long flow, four packets a
// millisecond, whose frames get lost, and the runs of packets a response
// makes. The loss is measured on the way and told 90 ms later.
func TestFECWindowRule(t *testing.T) {
	random := rand.New(rand.NewSource(11))
	for _, test := range []struct {
		name string
		lost func() bool
		// At most: repairs per source and sources lost for good, in the flow;
		// responses of 80 packets not whole.
		repairs, gone, short float64
	}{
		{"none", func() bool { return false }, 0, 0, 0},
		{"4%", independent(random, 0.04), 0.16, 0.0005, 0.02},
		{"17%", independent(random, 0.17), 0.42, 0.001, 0.03},
		{"20.7%", independent(random, 0.207), 0.52, 0.001, 0.03},
		{"13% in clumps", clumped(random, 0.13, 4), 0.42, 0.015, 0.10},
	} {
		t.Run(test.name, func(t *testing.T) {
			var (
				window    fecWindow
				rebuilder fec.Rebuilder
				measured  lossWindow
				now       = time.Unix(1000, 0)
				repairs   int
				got       int
				reports   []uint32
				clumps    []float64
				report    = fecUnknown
				clump     = 1.0
			)
			frame := func() (lost bool) {
				lost = test.lost()
				measured.record(lost)
				reports = append(reports, packLoss(measured.rate, measured.weight))
				clumps = append(clumps, measured.spread)
				if n := len(reports) - 400; n >= 0 && reports[n] != 0 {
					report, clump = reports[n], clumps[n]
				}
				return lost
			}
			supply := func(end bool) {
				n, count := window.missing(now, report, clump, false, end)
				for range n {
					repairs++
					body := window.append(nil, count)
					if !frame() {
						got += len(rebuilder.Repair(binary.BigEndian.Uint32(body), int(body[4]), binary.BigEndian.Uint16(body[5:]), body[fecRepairBody:]))
					}
				}
			}
			packet := make([]byte, 150)
			source := func() {
				random.Read(packet[:8])
				number := window.put(packet, now)
				if !frame() {
					got += 1 + len(rebuilder.Source(number, packet))
				}
				supply(false)
				now = now.Add(250 * time.Microsecond)
			}
			for range 4000 { // learning
				source()
			}
			const flow = 30_000
			repairs, got = 0, 0
			for range flow {
				source()
			}
			share, gone := float64(repairs)/flow, 1-float64(got)/flow
			short, extra := 0, 0
			const responses, packets = 300, 80
			for range responses {
				now = now.Add(200 * time.Millisecond)
				repairs, got = 0, 0
				for range packets {
					source()
				}
				now = now.Add(fecTime)
				told, together := report, clump
				supply(true)
				extra += repairs
				if got < packets {
					short++
				}
				if n, _ := window.missing(now, told, together, false, true); n != 0 {
					t.Fatalf("%d more repairs wanted right after the end", n)
				}
			}
			t.Logf("repairs %.1f%% of sources, %.3f%% gone; responses of %d packets: repairs %.1f%%, %.1f%% short",
				share*100, gone*100, packets, float64(extra)/responses/packets*100, float64(short)/responses*100)
			if share > test.repairs || gone > test.gone || float64(short)/responses > test.short {
				t.Errorf("want at most %.1f%%, %.3f%% and %.1f%%", test.repairs*100, test.gone*100, test.short*100)
			}
		})
	}
}

// Frames of an end that windows, to a receiver over a lossy hop and with the
// timer: everything arrives, small packets too, and reports say how losses
// come.
func TestFECWindowFrames(t *testing.T) {
	lose := clumped(rand.New(rand.NewSource(5)), 0.13, 3)
	var aStats, bStats FECStats
	var mu sync.Mutex
	seen := make(map[uint32]bool)
	largest, clump := 0, uint32(0)
	b := newFECReceiver(&bStats, nil)
	a := newFECSender(func(frame []byte) error {
		mu.Lock()
		defer mu.Unlock()
		largest = max(largest, len(frame))
		if kind := fecKind(frame[0]); kind != fecWindowSource && kind != fecWindowRepair {
			t.Errorf("a frame of type %d", kind)
		}
		if lose() {
			return nil
		}
		packet, rebuilt := b.receive(append([]byte(nil), frame...))
		if packet != nil {
			rebuilt = append(rebuilt, packet)
		}
		for _, p := range rebuilt {
			seen[binary.BigEndian.Uint32(p)] = true
		}
		return nil
	}, &aStats)
	defer a.close()
	aStats.windows.Store(true)
	const n = 6000
	for i := range n {
		size := fecMaxPacket
		if i%5 == 0 {
			size = 40
		}
		p := make([]byte, size)
		binary.BigEndian.PutUint32(p, uint32(i))
		aStats.measured.Store(packLoss(0.1, 100))
		aStats.reportDue.Store(true) // the largest frames there are
		if err := a.send(p); err != nil {
			t.Fatal(err)
		}
		if bStats.reportDue.Swap(false) {
			aStats.told.Store(bStats.measured.Load())
			aStats.toldClump.Store(bStats.measuredClump.Load())
			clump = max(clump, aStats.toldClump.Load()) // it moves with the last few losses
		}
		if i%80 == 79 {
			time.Sleep(2 * fecTime)
		}
	}
	time.Sleep(4 * fecTime)
	mu.Lock()
	defer mu.Unlock()
	t.Logf("%s; %d of %d packets missing, clump up to %.1f", aStats.String(), n-len(seen), n, unpackClump(byte(clump)))
	if missing := n - len(seen); missing > n/50 || bStats.Rebuilt.Load() < n/20 {
		t.Errorf("%d of %d packets missing, %d rebuilt", missing, n, bStats.Rebuilt.Load())
	}
	if largest > meowMaxPacket {
		t.Errorf("a frame of %d bytes, the limit is %d", largest, meowMaxPacket)
	}
	if aStats.PlainSent.Load() != 0 || clump < 17 || !bStats.windows.Load() || bStats.told.Load() == 0 {
		t.Errorf("plain %d, clump %d, windows %v, told %d", aStats.PlainSent.Load(), clump, bStats.windows.Load(), bStats.told.Load())
	}
}

// fecLine is a client and a server with a lossy downlink between them.
type fecLine struct {
	client *Client
	link   *lossyConn
}

type fecEnds struct {
	name                 string
	off                  bool // no FEC at all
	oldServer, oldClient bool // from before windows
}

func newFECLine(t *testing.T, ctx context.Context, ends fecEnds, lose func() bool, delay time.Duration, rate float64) *fecLine {
	t.Helper()
	defer fecBeforeWindows.Store(false)
	mode := testObfsMode{name: "meow", meow: "meow-password", fec: !ends.off}
	line := new(fecLine)
	fecBeforeWindows.Store(ends.oldServer)
	server := startMeterService(t, ctx, mode, sizeHandler{}, func(conn net.PacketConn) net.PacketConn {
		line.link = newLossyConn(conn, 0, delay, 1)
		line.link.lose = lose
		line.link.rate = rate / 8
		return line.link
	}, "127.0.0.1:0", 50, false)
	client, err := NewClient(ClientOptions{
		Context:       ctx,
		Dialer:        N.SystemDialer,
		Logger:        log.NewNOPFactory().Logger(),
		ServerAddress: server,
		MeowPassword:  mode.meow,
		MeowFEC:       mode.fec,
		ChromeParrot:  true,
		Password:      testPassword,
		TLSConfig:     clientTLS(t, ctx),
		Trace:         true, // counts frames by type
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.CloseWithError(io.EOF) })
	line.client = client
	fecBeforeWindows.Store(ends.oldClient)
	if _, err := fecDownload(ctx, client, 1); err != nil { // connects
		t.Fatal(err)
	}
	return line
}

// Each end works with one from before windows, and two that read them use
// them from the second flight on.
func TestFECWindowPeers(t *testing.T) {
	for _, ends := range []fecEnds{
		{name: "both new"}, {name: "old server", oldServer: true}, {name: "old client", oldClient: true}, {name: "both old", oldServer: true, oldClient: true},
	} {
		t.Run(ends.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			line := newFECLine(t, ctx, ends, independent(rand.New(rand.NewSource(2)), 0.1), 10*time.Millisecond, 0)
			for range 3 {
				if _, err := fecDownload(ctx, line.client, 1<<20); err != nil {
					t.Fatal(err)
				}
			}
			conn := line.client.fecConn.Load()
			t.Logf("%s", conn.stats.String())
			conn.sender.mu.Lock()
			up := conn.sender.window != nil
			conn.sender.mu.Unlock()
			down, groups := conn.stats.rx[fecWindowSource].Load(), conn.stats.rx[fecSourceFrame].Load()
			t.Logf("bytes down in windows %d, in generations %d", down, groups)
			if ends.oldServer || ends.oldClient {
				if up || down > 0 || groups < 2<<20 {
					t.Error("windows with an end that does not read them")
				}
			} else if !up || down < 2<<20 || groups > 64<<10 {
				t.Error("two ends that read windows do not use them from the start")
			}
			if conn.stats.Rebuilt.Load() == 0 {
				t.Error("nothing rebuilt")
			}
		})
	}
}

// Windows against generations on the same machine at the same time, one
// download after the other: HACHIMI_METER=1, without -race. HACHIMI_WINDOW_LOSS
// picks one of the paths, HACHIMI_WINDOW_ROUNDS the rounds of 10 MB (2) and
// HACHIMI_WINDOW_SEED other losses.
var fecWindowPaths = []struct {
	name string
	lose func(*rand.Rand) func() bool
}{
	{"4", func(r *rand.Rand) func() bool { return independent(r, 0.04) }},
	{"17", func(r *rand.Rand) func() bool { return independent(r, 0.17) }},
	{"20.7", func(r *rand.Rand) func() bool { return independent(r, 0.207) }},
	{"13 in clumps", func(r *rand.Rand) func() bool { return clumped(r, 0.13, 4) }},
}

func TestFECWindowMeter(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 to compare windows with generations")
	}
	rounds, err := strconv.Atoi(os.Getenv("HACHIMI_WINDOW_ROUNDS"))
	if err != nil || rounds < 1 {
		rounds = 2
	}
	seed, _ := strconv.ParseInt(os.Getenv("HACHIMI_WINDOW_SEED"), 10, 64)
	only := os.Getenv("HACHIMI_WINDOW_LOSS")
	if only == "" {
		only = "17"
	}
	for _, path := range fecWindowPaths {
		if path.name == only {
			t.Run(path.name, func(t *testing.T) { testFECWindowMeter(t, path.lose, rounds, 21+seed) })
		}
	}
}

func testFECWindowMeter(t *testing.T, lose func(*rand.Rand) func() bool, rounds int, seed int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	const delay = 100 * time.Millisecond
	both := []fecEnds{{name: "generations", oldServer: true, oldClient: true}, {name: "windows"}}
	var lines []*fecLine
	for _, ends := range both {
		lines = append(lines, newFECLine(t, ctx, ends, lose(rand.New(rand.NewSource(seed))), delay, 50e6))
	}
	for _, step := range []struct {
		size, times int
		load        bool // during a download of 10 MB
	}{{10e6, rounds, false}, {1e6, 8 * rounds, false}, {100e3, 20 * rounds, false}, {5, 40 * rounds, false}, {5, 4 * rounds, true}} {
		times := make([][]time.Duration, len(both))
		var sources, repairs, up, frames, full [2]uint64
		var told [2]float64 // the highest loss reported after a download
		for round := range step.times {
			for k := range both {
				i := (k + round) % 2 // who goes first alternates
				line := lines[i]
				stats := &line.client.fecConn.Load().stats
				line.link.mu.Lock()
				sent, dropped := line.link.sent, line.link.full
				line.link.mu.Unlock()
				s, r, u := stats.SourcesReceived.Load(), stats.RepairsReceived.Load(), stats.PlainSent.Load()+stats.SourcesSent.Load()+stats.RepairsSent.Load()
				if !step.load {
					elapsed, err := fecDownload(ctx, line.client, step.size)
					if err != nil {
						t.Fatal(err)
					}
					times[i] = append(times[i], elapsed)
					time.Sleep(100 * time.Millisecond)
				} else {
					done := make(chan error, 1)
					go func() { _, err := fecDownload(ctx, line.client, 10e6); done <- err }()
					time.Sleep(500 * time.Millisecond)
					for running := true; running; {
						elapsed, err := fecDownload(ctx, line.client, step.size)
						if err != nil {
							t.Fatal(err)
						}
						select {
						case err := <-done:
							if err != nil {
								t.Fatal(err)
							}
							running = false
						case <-time.After(30 * time.Millisecond):
							times[i] = append(times[i], elapsed)
						}
					}
				}
				sources[i] += stats.SourcesReceived.Load() - s
				repairs[i] += stats.RepairsReceived.Load() - r
				line.link.mu.Lock()
				frames[i] += uint64(line.link.sent - sent)
				full[i] += uint64(line.link.full - dropped)
				line.link.mu.Unlock()
				share, _ := unpackLoss(stats.measured.Load())
				told[i] = max(told[i], share)
				up[i] += stats.PlainSent.Load() + stats.SourcesSent.Load() + stats.RepairsSent.Load() - u
			}
		}
		for i, ends := range both {
			sorted := slices.Clone(times[i])
			slices.Sort(sorted)
			at := func(share float64) time.Duration {
				return sorted[min(int(share*float64(len(sorted))), len(sorted)-1)].Round(time.Millisecond)
			}
			waited := 0
			for _, elapsed := range sorted {
				if elapsed > at(0.5)+delay*3/4 {
					waited++
				}
			}
			var sum time.Duration
			for _, elapsed := range sorted {
				sum += elapsed - delay
			}
			name := fmt.Sprint(step.size, " B")
			if step.load {
				name += " under load"
			}
			t.Logf("%-15s %-11s p50 %v p90 %v p99 %v, net %.1f Mbit/s, %d of %d waited, repairs %.1f%% of sources, port dropped %.2f%%, loss told up to %.0f%%, %d datagrams up",
				name, ends.name, at(0.5), at(0.9), at(0.99), float64(step.size*len(sorted))*8/1e6/sum.Seconds(), waited, len(sorted),
				100*float64(repairs[i])/float64(max(sources[i], 1)), 100*float64(full[i])/float64(max(frames[i], 1)), told[i]*100, up[i])
		}
	}
}

// A stream of 50 packets a second of 160 bytes, as a call has them, echoed over
// a downlink that loses some: what stays lost and how late the rest is.
// HACHIMI_METER=1, without -race.
func TestFECWindowDatagrams(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 for the datagram measurement")
	}
	for _, loss := range []float64{0.03, 0.10} {
		t.Run(fmt.Sprint(loss*100, "%"), func(t *testing.T) {
			for _, ends := range []fecEnds{{name: "no fec", off: true}, {name: "generations", oldServer: true, oldClient: true}, {name: "windows"}} {
				t.Run(ends.name, func(t *testing.T) {
					t.Parallel()
					testFECDatagrams(t, ends, loss)
				})
			}
		})
	}
}

func testFECDatagrams(t *testing.T, ends fecEnds, loss float64) {
	const count, size, every = 1500, 160, 20 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	fecLineMutex.Lock() // fecBeforeWindows is for one at a time
	line := newFECLine(t, ctx, ends, independent(rand.New(rand.NewSource(31)), loss), 50*time.Millisecond, 0)
	fecLineMutex.Unlock()
	conn, err := line.client.ListenPacket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var mu sync.Mutex
	sent, late := make([]time.Time, count), make([]time.Duration, count)
	go func() {
		b := make([]byte, 2048)
		for {
			n, _, err := conn.ReadFrom(b)
			if err != nil {
				return
			}
			if i := binary.BigEndian.Uint32(b); n == size && i < count {
				mu.Lock()
				if late[i] == 0 {
					late[i] = time.Since(sent[i])
				}
				mu.Unlock()
			}
		}
	}()
	before, _ := line.link.counts()
	p := make([]byte, size)
	destination := M.ParseSocksaddr("1.2.3.4:53")
	tick := time.NewTicker(every)
	defer tick.Stop()
	for i := range count {
		binary.BigEndian.PutUint32(p, uint32(i))
		mu.Lock()
		sent[i] = time.Now()
		mu.Unlock()
		if _, err := conn.WriteTo(p, destination); err != nil {
			t.Fatal(err)
		}
		<-tick.C
	}
	time.Sleep(time.Second)
	after, _ := line.link.counts()
	mu.Lock()
	defer mu.Unlock()
	var arrived []time.Duration
	for _, d := range late {
		if d > 0 {
			arrived = append(arrived, d)
		}
	}
	slices.Sort(arrived)
	if len(arrived) == 0 {
		t.Fatal("nothing arrived")
	}
	at := func(share float64) time.Duration {
		return arrived[int(share*float64(len(arrived)-1))].Round(100 * time.Microsecond)
	}
	t.Logf("%d of %d lost (%.2f%%), p50 %v p99 %v, %.2f datagrams down for each", count-len(arrived), count,
		100*float64(count-len(arrived))/count, at(0.5), at(0.99), float64(after-before)/count)
}

var fecLineMutex sync.Mutex
