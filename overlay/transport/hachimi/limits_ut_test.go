package hachimi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// A UDP payload ceiling, not an IP MTU. Drop oversize datagrams silently
// in either direction, as on a tunnel that does not return Packet Too Big.
type payloadCeiling struct {
	net.PacketConn
	limit int
	drops atomic.Int64
}

func (c *payloadCeiling) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		n, a, err := c.PacketConn.ReadFrom(p)
		if err != nil || n <= c.limit {
			return n, a, err
		}
		c.drops.Add(1)
	}
}

func (c *payloadCeiling) WriteTo(p []byte, a net.Addr) (int, error) {
	if len(p) > c.limit {
		c.drops.Add(1)
		return len(p), nil
	}
	return c.PacketConn.WriteTo(p, a)
}

// Use the same local endpoints, non-parrot defaults and path ceilings for
// every codec. Count successful authentication separately from payload I/O.
func TestPathLimits(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 for path limit measurements")
	}
	for _, family := range []struct {
		name, address string
		headers       int64
	}{
		{"ipv4", "127.0.0.1:0", 28}, {"ipv6", "[::1]:0", 48},
	} {
		t.Run(family.name, func(t *testing.T) {
			if family.name == "ipv6" {
				pc, err := net.ListenPacket("udp6", family.address)
				if err != nil {
					t.Skipf("IPv6 loopback unavailable: %v", err)
				}
				pc.Close()
			}
			for _, mode := range append(testObfs, adaptiveMode) {
				t.Run(mode.name, func(t *testing.T) {
					t.Run("capped", func(t *testing.T) { measureCappedUpload(t, mode, family.address, family.headers) })
					for _, limit := range []int{meowMaxDatagram, meowMaxDatagram - 1} {
						t.Run(fmt.Sprintf("udp-%d", limit), func(t *testing.T) { measureHandshakes(t, mode, family.address, limit) })
					}
				})
			}
		})
	}
}

func measureHandshakes(t *testing.T, mode testObfsMode, address string, limit int) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ceiling := &payloadCeiling{limit: limit}
	server := startTestServiceAt(t, ctx, mode, echoHandler{}, func(pc net.PacketConn) net.PacketConn { ceiling.PacketConn = pc; return ceiling }, address)
	const trials = 3
	success := 0
	for range trials {
		client, err := NewClient(ClientOptions{
			Context: ctx, Dialer: N.SystemDialer, ServerAddress: server, Password: testPassword, TLSConfig: clientTLS(t, ctx),
			GeckoPassword: mode.gecko, MeowPassword: mode.meow, MeowAdaptiveMTU: mode.adaptive,
		})
		if err != nil {
			t.Fatal(err)
		}
		attempt, stop := context.WithTimeout(ctx, 1200*time.Millisecond)
		_, err = client.offer(attempt)
		stop()
		client.CloseWithError(io.EOF)
		if err == nil {
			success++
		} else if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	}
	t.Logf("authenticated=%d/%d oversize drops=%d", success, trials, ceiling.drops.Load())
	if (limit == meowMaxDatagram || mode.meow == "" || mode.adaptive) && success != trials {
		t.Error("expected all handshakes to fit")
	}
	if success != trials && ceiling.drops.Load() == 0 {
		t.Error("handshake failed without an oversize datagram")
	}
	if mode.meow != "" && !mode.adaptive && limit < meowMaxDatagram && ceiling.drops.Load() == 0 {
		t.Error("maximum-size Meow datagram not exercised")
	}
}

func measureCappedUpload(t *testing.T, mode testObfsMode, address string, headers int64) {
	const mbps = 12
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	meter := new(wireMeter)
	server := startTestServiceAt(t, ctx, mode, transferHandler{}, func(pc net.PacketConn) net.PacketConn { meter.PacketConn = pc; return meter }, address)
	client, err := NewClient(ClientOptions{
		Context: ctx, Dialer: N.SystemDialer, ServerAddress: server, Password: testPassword, TLSConfig: clientTLS(t, ctx),
		GeckoPassword: mode.gecko, MeowPassword: mode.meow, MeowAdaptiveMTU: mode.adaptive,
		Congestion: congestion.Options{Limiter: congestion.NewRateLimiter(mbps * 1_000_000 / 8)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseWithError(io.EOF)
	upload, interactive := meterStream(t, ctx, client, 'U'), meterStream(t, ctx, client, 'E')
	echoOnce(t, interactive, 64)
	payload := make([]byte, meterSize)
	up0, down0, packets0 := meter.up.Load(), meter.down.Load(), meter.upPackets.Load()
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		_, err := upload.Write(payload)
		if err == nil {
			_, err = io.ReadFull(upload, make([]byte, 1))
		}
		done <- err
	}()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	var samples []time.Duration
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			elapsed := time.Since(start).Seconds()
			if len(samples) == 0 {
				t.Fatal("no loaded RTT samples")
			}
			p99 := meterP99(samples)
			up, down, packets := meter.up.Load()-up0, meter.down.Load()-down0, meter.upPackets.Load()-packets0
			wire := float64(up+headers*packets) * 8e-6 / elapsed
			t.Logf("UDP up=%d down=%d B, goodput=%.2f Mbit/s, estimated IP up=%.2f Mbit/s (cap=%d, delta=%+.2f%%), loaded echoes=%d p99=%v", up, down, meterSize*8e-6/elapsed, wire, mbps, 100*(wire/mbps-1), len(samples), p99)
			return
		case <-tick.C:
			samples = append(samples, echoOnce(t, interactive, 64))
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestPathCongestion(t *testing.T) {
	limiter := congestion.NewRateLimiter(1_000_000)
	for _, tc := range []struct {
		peer          string
		gecko         bool
		framing, want uint64
	}{
		{"192.0.2.1:443", false, 0, 0},
		{"[::ffff:192.0.2.1]:443", false, 36, 36},
		{"[2001:db8::1]:443", false, 0, 20},
		{"[2001:db8::1]:443", false, 36, 56},
		{"[2001:db8::1]:443", true, 0, 28},
		{"192.0.2.1:443", true, 0, 8},
	} {
		base := congestion.Options{Limiter: limiter, DatagramOverhead: tc.framing}
		cc := pathCongestion(base, M.ParseSocksaddr(tc.peer), tc.gecko)
		if cc.Limiter != limiter || cc.DatagramOverhead != tc.want {
			t.Fatalf("%+v: overhead=%d, shared=%v", tc, cc.DatagramOverhead, cc.Limiter == limiter)
		}
	}
}
