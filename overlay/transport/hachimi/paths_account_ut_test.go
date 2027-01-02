package hachimi

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/log"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// quic-go's default is not a measurement, 100 ms that were measured are.
func TestRTTMeasured(t *testing.T) {
	const ms = time.Millisecond
	for _, c := range []struct {
		stats    quic.ConnectionStats
		measured bool
	}{
		{quic.ConnectionStats{}, false},
		{quic.ConnectionStats{MinRTT: 100 * ms, LatestRTT: 100 * ms, SmoothedRTT: 100 * ms}, false},
		{quic.ConnectionStats{MinRTT: 100 * ms, LatestRTT: 100 * ms, SmoothedRTT: 100 * ms, MeanDeviation: 50 * ms}, true},
		{quic.ConnectionStats{MinRTT: 1, LatestRTT: 1, SmoothedRTT: 1}, true}, // the deviation is kept in microseconds
	} {
		if rttMeasured(c.stats) != c.measured {
			t.Errorf("%+v: not %v", c.stats, c.measured)
		}
	}
}

func TestPathCurrentRTT(t *testing.T) {
	const ms = time.Millisecond
	var w pathSamples
	if w.low() != 0 {
		t.Fatal("no samples")
	}
	// Two of the first three packets were rebuilt, or waited in a queue.
	w.addReading(180*ms, 0)
	w.addReading(181*ms, 0)
	w.addReading(100*ms, 0)
	if got := w.low(); got != 100*ms {
		t.Fatalf("%v, want what the path takes, 100ms", got)
	}
	w.addReading(161*ms, 60*ms)
	if got := w.rtt[len(w.rtt)-1]; got != 101*ms {
		t.Fatalf("%v, want the reading less the queue", got)
	}
	for i := range 2 * pathWindow {
		w.addReading(100*ms+time.Duration(i+2), 0)
	}
	// A path that became slower shows it, no later than the median did.
	rounds := 0
	for ; w.low() < 200*ms; rounds++ {
		w.addReading(200*ms+time.Duration(rounds), 0)
	}
	if rounds > pathWindow/2 {
		t.Fatalf("%d rounds until a slower path shows", rounds)
	}
}

// With FEC, a path's loss is what it drops, not what QUIC misses.
func TestPathCurrentLoss(t *testing.T) {
	s := &pathSelector{curSent: []uint64{1000}, curLost: []uint64{10}}
	if got := s.currentLoss(); got != 0.01 {
		t.Fatalf("without FEC: %v", got)
	}
	s.stats = new(FECStats)
	if got := s.currentLoss(); got != 0.01 {
		t.Fatalf("nothing reported yet: %v", got)
	}
	s.stats.told.Store(packLoss(0.1, 500))
	s.stats.measured.Store(packLoss(0.2, 500))
	if got := s.currentLoss(); got < 0.279 || got > 0.281 {
		t.Fatalf("%v, want 0.28", got)
	}
}

// ownQueues is a narrow way up on which every address has a queue of its own.
type ownQueues struct {
	*narrowUplink
	each map[string]chan lossyDatagram
	free map[string]time.Time
}

func (c *ownQueues) fill() {
	for {
		b := make([]byte, 2048)
		n, addr, err := c.PacketConn.ReadFrom(b)
		if err != nil {
			for _, queue := range c.each {
				close(queue)
			}
			return
		}
		key, out := addr.String(), time.Now()
		if c.each[key] == nil {
			queue := make(chan lossyDatagram, 1<<12)
			c.each[key] = queue
			go func() {
				for d := range queue {
					time.Sleep(time.Until(d.due))
					select {
					case c.up <- d:
					case <-c.closed:
						return
					}
				}
			}()
		}
		free := c.free[key]
		if free.Sub(out) > c.buffer {
			continue
		}
		if free.After(out) {
			out = free
		}
		c.free[key] = out.Add(time.Duration(float64(n+28) / c.rate * float64(time.Second)))
		c.each[key] <- lossyDatagram{b[:n], addr, c.free[key].Add(c.delay)}
	}
}

func (c *ownQueues) ReadFrom(b []byte) (int, net.Addr, error) {
	select {
	case d := <-c.up:
		return copy(b, d.data), d.addr, nil
	case <-c.closed:
		return 0, nil, net.ErrClosed
	}
}

// How often connections move between paths that are alike, and how soon they
// leave a slow one.
func TestPathChoiceMeter(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 to count the switches between paths")
	}
	const ms = time.Millisecond
	for _, c := range []struct {
		name    string
		clients int
		loss    float64 // of the way down
		traffic string  // one way through a narrow port, or small exchanges
		slow    time.Duration
	}{
		{"alike, loss 13%", 120, 0.13, "echo", 0},
		{"alike, uploads", 12, 0, "up", 0},
		{"alike, downloads, loss 13%", 12, 0.13, "down", 0},
		{"slow at first", 60, 0, "echo", 60 * ms},
		{"slow at first, loss 13%", 60, 0.13, "echo", 60 * ms},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			const oneWay = 50 * ms
			start := func(seed int64) M.Socksaddr {
				server := startServiceWith(t, ctx, func(conn net.PacketConn) net.PacketConn {
					raisePathBuffers(conn)
					down := newLossyConn(conn, c.loss, oneWay, seed)
					if c.traffic == "down" {
						down.rate = 10e6 / 8
					}
					if c.traffic != "up" {
						return down
					}
					link := &ownQueues{&narrowUplink{lossyConn: down, up: make(chan lossyDatagram, 1<<12), rate: 10e6 / 8, buffer: 200 * ms, delay: oneWay}, make(map[string]chan lossyDatagram), make(map[string]time.Time)}
					go link.fill()
					return link
				}, "127.0.0.1:0", ServiceOptions{Logger: log.NewNOPFactory().Logger(), MeowPassword: "meow-password", MeowFEC: true, Handler: endlessHandler{}})
				if c.slow == 0 {
					return server
				}
				return startRouteRelay(t, server, func(index int) time.Duration {
					if index == 0 {
						return c.slow
					}
					return 0
				}, nil)
			}
			shared := M.Socksaddr{}
			if c.traffic == "echo" && c.slow == 0 {
				shared = start(1)
			}
			var switches, moved atomic.Int32
			var access sync.Mutex
			var waits []time.Duration
			var running sync.WaitGroup
			for i := range c.clients {
				server := shared
				if !server.IsValid() {
					server = start(int64(i))
				}
				client := startClient(t, ClientOptions{
					Context: ctx, Dialer: N.SystemDialer, Logger: log.NewNOPFactory().Logger(), ServerAddress: server,
					MeowPassword: "meow-password", MeowFEC: true, Password: testPassword, TLSConfig: clientTLS(t, ctx),
					PathSelection: PathSelectionOptions{Enabled: true},
				})
				var count atomic.Int32
				var began time.Time
				client.onPathSwitch = func() {
					switches.Add(1)
					if count.Add(1) == 1 {
						moved.Add(1)
						access.Lock()
						waits = append(waits, time.Since(began))
						access.Unlock()
					}
				}
				running.Go(func() {
					time.Sleep(time.Duration(i) * 1500 * ms / time.Duration(c.clients))
					began = time.Now()
					conn, err := client.DialConn(ctx, M.ParseSocksaddr(c.traffic+".test:80"))
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.Close()
					block := make([]byte, 16<<10)
					if c.traffic != "up" {
						go func() { _, _ = io.Copy(io.Discard, conn) }()
						block = block[:4<<10]
					}
					if c.traffic == "down" {
						if _, err := conn.Write(block[:1]); err != nil {
							t.Error(err)
						}
						time.Sleep(15 * time.Second)
						return
					}
					_ = conn.SetWriteDeadline(began.Add(15 * time.Second))
					for time.Since(began) < 15*time.Second {
						if _, err := conn.Write(block); err != nil {
							return
						}
						if c.traffic == "echo" {
							time.Sleep(50 * ms)
						}
					}
				})
			}
			running.Wait()
			slices.Sort(waits)
			line := fmt.Sprintf("%d of %d connections moved (%.1f%%), %d switches", moved.Load(), c.clients, 100*float64(moved.Load())/float64(c.clients), switches.Load())
			if n := len(waits); n > 0 {
				line += fmt.Sprintf("; the first after %v median, %v p90", waits[n/2].Round(ms), waits[n*9/10].Round(ms))
			}
			t.Log(line)
		})
	}
}
