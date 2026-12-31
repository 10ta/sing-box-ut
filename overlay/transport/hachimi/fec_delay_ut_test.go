package hachimi

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// The clocks start anywhere and wrap; only what varies counts.
func TestFECDelays(t *testing.T) {
	var d fecDelays
	now := time.Now()
	ahead := uint32(1<<32 - 40_000) // the peer's clock wraps between the frames
	for i, delay := range []uint32{50_000, 53_000, 90_000, 61_000} {
		left := uint32(1_000 + 20_000*i)
		d.arrived(left, left+ahead+delay, now)
	}
	if queue, ok := d.Round(); !ok || queue != 0 {
		t.Fatalf("the smallest is the base: %v, %v", queue, ok)
	}
	if _, ok := d.Round(); ok {
		t.Fatal("nothing arrived since")
	}
	d.arrived(100_000, 100_000+ahead+62_000, now)
	if queue, ok := d.Round(); !ok || queue != 12*time.Millisecond {
		t.Fatalf("queue %v, %v, want 12ms", queue, ok)
	}
	// An emptier path is the new base at once, a longer one after a while.
	for _, c := range []struct {
		after time.Duration
		delay uint32
		want  time.Duration
	}{{time.Second, 48_000, 0}, {2 * time.Second, 78_000, 30 * time.Millisecond}, {11 * time.Second, 78_000, 30 * time.Millisecond}, {22 * time.Second, 78_000, 0}} {
		d.arrived(100_000, 100_000+ahead+c.delay, now.Add(c.after))
		if queue, _ := d.Round(); queue != c.want {
			t.Errorf("after %v: queue %v, want %v", c.after, queue, c.want)
		}
	}
}

// Frames reach a peer only if it says that it reads arrivals, and then it
// learns the queue in its own direction.
func TestFECArrivalFrames(t *testing.T) {
	for _, mute := range []string{"", "a", "b"} {
		t.Run("mute="+mute, func(t *testing.T) {
			type end struct {
				stats    FECStats
				sender   *fecSender
				receiver *fecReceiver
				access   sync.Mutex
				frames   [][]byte
				arrivals int
			}
			start := func(muted bool) *end {
				e := new(end)
				e.stats.mute = muted
				e.sender = newFECSender(func(frame []byte) error {
					e.access.Lock()
					defer e.access.Unlock()
					e.frames = append(e.frames, slices.Clone(frame))
					if fecKind(frame[0]) == fecArrivalFrame {
						e.arrivals++
					}
					return nil
				}, &e.stats)
				t.Cleanup(e.sender.close)
				e.receiver = newFECReceiver(&e.stats, nil)
				e.receiver.arrival = e.sender.told
				return e
			}
			a, b := start(mute == "a"), start(mute == "b")
			move := func(from, to *end) {
				from.access.Lock()
				frames := from.frames
				from.frames = nil
				from.access.Unlock()
				for _, frame := range frames {
					to.receiver.receive(frame)
					to.sender.answer(to.receiver)
				}
			}
			send := func(count int, late time.Duration) {
				for i := range count {
					if err := a.sender.send(make([]byte, 1000)); err != nil {
						t.Fatal(err)
					}
					if i%2 == 0 { // an acknowledgment
						if err := b.sender.send(make([]byte, 40)); err != nil {
							t.Fatal(err)
						}
					}
					time.Sleep(time.Millisecond)
					if late == 0 {
						move(a, b)
						move(b, a)
					}
				}
				time.Sleep(late)
				move(a, b)
				move(b, a)
			}
			send(200, 0)
			first, known := a.stats.delays.Round()
			send(16, 60*time.Millisecond)
			queue, again := a.stats.delays.Round()
			t.Logf("%d arrivals told, queue %v, then %v", b.arrivals, first, queue)
			if mute != "" {
				if known || again || b.arrivals != 0 {
					t.Fatal("arrivals to an end that does not read them")
				}
				return
			}
			if !known || !again || first != 0 || queue < 50*time.Millisecond {
				t.Fatalf("known %v %v", known, again)
			}
			if b.arrivals < 5 || b.arrivals > 40 {
				t.Errorf("%d arrivals in half a second", b.arrivals)
			}
		})
	}
	var short FECStats
	s := newFECSender(func([]byte) error { return nil }, &short)
	defer s.close()
	for _, body := range [][]byte{nil, {0}, make([]byte, fecArrivalSize), binary.BigEndian.AppendUint32([]byte{0, 1}, 5)} {
		s.told(body, time.Now())
	}
	if _, ok := short.delays.Round(); ok {
		t.Fatal("a time for a frame that never left")
	}
}

// narrowUplink holds what arrives in the queue of a narrow port.
type narrowUplink struct {
	*lossyConn // the way down
	up         chan lossyDatagram
	rate       float64 // bytes per second
	buffer     time.Duration
	delay      time.Duration
}

func (c *narrowUplink) fill() {
	var free time.Time
	for {
		b := make([]byte, 2048)
		n, addr, err := c.PacketConn.ReadFrom(b)
		if err != nil {
			close(c.up)
			return
		}
		out := time.Now()
		if free.Sub(out) > c.buffer {
			continue
		}
		if free.After(out) {
			out = free
		}
		free = out.Add(time.Duration(float64(n+28) / c.rate * float64(time.Second)))
		c.up <- lossyDatagram{b[:n], addr, free.Add(c.delay)}
	}
}

func (c *narrowUplink) ReadFrom(b []byte) (int, net.Addr, error) {
	d, ok := <-c.up
	if !ok {
		return 0, nil, net.ErrClosed
	}
	time.Sleep(time.Until(d.due))
	return copy(b, d.data), d.addr, nil
}

type endlessHandler struct{ echoHandler }

func (endlessHandler) NewConnectionEx(_ context.Context, c net.Conn, _, destination M.Socksaddr, _ N.CloseHandlerFunc) {
	go func() {
		defer c.Close()
		switch destination.Fqdn {
		case "down.test":
			var command [1]byte
			_, _ = io.ReadFull(c, command[:])
			for block := make([]byte, 64<<10); ; {
				if _, err := c.Write(block); err != nil {
					return
				}
			}
		case "up.test":
			_, _ = io.Copy(io.Discard, c)
		default:
			_, _ = io.Copy(c, c)
		}
	}()
}

// A download by itself, and beside an upload that fills the narrow way up.
func TestDuplexMeter(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 to measure a download beside an upload")
	}
	defer fecBeforeArrivals.Store(false)
	for _, line := range []struct {
		name     string
		down, up float64 // Mbit/s
		buffer   time.Duration
		capped   uint64 // the client's max_mbps; 0: BBR finds the rate
	}{{"40 down 10 up", 40, 10, 200 * time.Millisecond, 0}, {"40 down 10 up, bloated", 40, 10, 200 * time.Millisecond, 12}} {
		for _, mute := range []bool{true, false, true, false} {
			t.Run(fmt.Sprintf("%s/arrivals=%t", line.name, !mute), func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				fecBeforeArrivals.Store(mute)
				const oneWay = 50 * time.Millisecond
				server := startServiceWith(t, ctx, func(conn net.PacketConn) net.PacketConn {
					raisePathBuffers(conn)
					down := newLossyConn(conn, 0, oneWay, 1)
					down.rate = line.down * 1e6 / 8
					link := &narrowUplink{lossyConn: down, up: make(chan lossyDatagram, 1<<14), rate: line.up * 1e6 / 8, buffer: line.buffer, delay: oneWay}
					go link.fill()
					return link
				}, "127.0.0.1:0", ServiceOptions{Logger: log.NewNOPFactory().Logger(), MeowPassword: "meow-password", MeowFEC: true, Handler: endlessHandler{}})
				client := startClient(t, ClientOptions{
					Context: ctx, Dialer: N.SystemDialer, Logger: log.NewNOPFactory().Logger(), ServerAddress: server,
					MeowPassword: "meow-password", MeowFEC: true, Password: testPassword, TLSConfig: clientTLS(t, ctx),
					Congestion: congestion.Options{Limiter: congestion.NewRateLimiter(line.capped * 1_000_000 / 8)},
				})
				open := func(host string) net.Conn {
					conn, err := client.DialConn(ctx, M.ParseSocksaddr(host+":80"))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { conn.Close() })
					return conn
				}
				var got, put atomic.Int64
				download := open("down.test")
				if _, err := download.Write([]byte{1}); err != nil {
					t.Fatal(err)
				}
				go func() {
					for b := make([]byte, 64<<10); ; {
						n, err := download.Read(b)
						got.Add(int64(n))
						if err != nil {
							return
						}
					}
				}()
				probe := open("echo.test")
				measure := func(d time.Duration) (down, up float64, median time.Duration) {
					was, wasUp, start := got.Load(), put.Load(), time.Now()
					var waits []time.Duration
					for time.Since(start) < d {
						waits = append(waits, echoOnce(t, probe, 64))
						time.Sleep(50 * time.Millisecond)
					}
					slices.Sort(waits)
					seconds := time.Since(start).Seconds()
					return float64(got.Load()-was) * 8e-6 / seconds, float64(put.Load()-wasUp) * 8e-6 / seconds, waits[len(waits)/2]
				}
				time.Sleep(3 * time.Second)
				alone, _, quiet := measure(4 * time.Second)
				upload := open("up.test")
				go func() {
					for b := make([]byte, 16<<10); ; {
						n, err := upload.Write(b)
						put.Add(int64(n))
						if err != nil {
							return
						}
					}
				}()
				time.Sleep(3 * time.Second)
				beside, up, busy := measure(8 * time.Second)
				t.Logf("download alone %.1f, beside the upload %.1f Mbit/s (%.0f%%), upload %.1f; a small request %v, %v", alone, beside, 100*beside/alone, up, quiet.Round(time.Millisecond), busy.Round(time.Millisecond))
			})
		}
	}
}
