package hachimi

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

const bulkFlows = 4
const bulkStreamSize = meterSize / bulkFlows

// Time to first application byte on a fresh TCP stream of a warm connection.
// Include the request header and server response, not a whole-stream echo.
func shortRequest(t *testing.T, ctx context.Context, client *Client, parent *clientQUICConnection) time.Duration {
	t.Helper()
	start := time.Now()
	c, err := client.DialConn(ctx, M.ParseSocksaddr("short.test:80"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stream := c.(*clientConn)
	if stream.parent != parent {
		t.Fatal("short request opened another QUIC connection")
	}
	if err = c.SetDeadline(start.Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Write([]byte{'E', 42}); err != nil {
		t.Fatal(err)
	}
	var response [1]byte
	if _, err = io.ReadFull(c, response[:]); err != nil || response[0] != 42 {
		t.Fatalf("short response: %v, %v", response, err)
	}
	return time.Since(start)
}

func TestLoadedFirstByte(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 for stream scheduling measurements")
	}
	for _, direction := range []string{"upload", "download"} {
		for _, startup := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/startup=%t", direction, startup), func(t *testing.T) { measureFirstByte(t, direction, startup) })
		}
	}
}

func measureFirstByte(t *testing.T, direction string, startup bool) {
	const mbps = 12
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	mode := adaptiveMode
	server := startMeterService(t, ctx, mode, transferHandler{}, nil, "127.0.0.1:0", mbps, startup)
	client, err := NewClient(ClientOptions{
		Context: ctx, Dialer: N.SystemDialer, ServerAddress: server, Password: testPassword, TLSConfig: clientTLS(t, ctx),
		MeowPassword: mode.meow, MeowAdaptiveMTU: mode.adaptive,
		Congestion: congestion.Options{StreamStartup: startup, Limiter: congestion.NewRateLimiter(mbps * 1_000_000 / 8)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseWithError(io.EOF)
	parent, err := client.offer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	shortRequest(t, ctx, client, parent)
	// Four equal transfers share one limiter. Keep each active throughout the
	// sample window, stop sampling on the first completion, drain all four.
	payload := make([]byte, bulkStreamSize)
	type result struct {
		elapsed time.Duration
		err     error
	}
	done := make(chan result, bulkFlows)
	start := time.Now()
	for range bulkFlows {
		c, err := client.DialConn(ctx, M.ParseSocksaddr("bulk.test:80"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		if c.(*clientConn).parent != parent {
			t.Fatal("bulk stream reconnected")
		}
		if err = c.SetDeadline(start.Add(26 * time.Second)); err != nil {
			t.Fatal(err)
		}
		go func() {
			err := runBulk(c, direction, payload)
			done <- result{time.Since(start), err}
		}()
	}
	time.Sleep(300 * time.Millisecond)
	var samples []time.Duration
	var elapsed time.Duration
	var sampleEnds []time.Duration
	firstDone := time.Duration(1<<63 - 1)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for completed := 0; completed < bulkFlows; {
		select {
		case r := <-done:
			if r.err != nil {
				t.Fatal(r.err)
			}
			firstDone = min(firstDone, r.elapsed)
			elapsed = max(elapsed, r.elapsed)
			completed++
		case <-tick.C:
			if completed == 0 {
				samples = append(samples, shortRequest(t, ctx, client, parent))
				sampleEnds = append(sampleEnds, time.Since(start))
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	// Exclude requests crossing the first bulk completion even if a result
	// raced a tick or arrived out of order.
	n, _ := slices.BinarySearch(sampleEnds, firstDone)
	samples = samples[:n]
	if len(samples) < 100 {
		t.Fatalf("only %d loaded requests", len(samples))
	}
	slices.Sort(samples)
	t.Logf("short streams=%d first byte p95=%v p99=%v bulk=%.2f Mbit/s", len(samples), samples[(95*len(samples)-1)/100], samples[(99*len(samples)-1)/100], meterSize*8e-6/elapsed.Seconds())
}

func runBulk(c net.Conn, direction string, payload []byte) error {
	if direction == "download" {
		if _, err := c.Write([]byte{'d'}); err != nil {
			return err
		}
		_, err := io.CopyN(io.Discard, c, int64(len(payload)))
		return err
	}
	if _, err := c.Write([]byte{'u'}); err != nil {
		return err
	}
	if _, err := c.Write(payload); err != nil {
		return err
	}
	var ack [1]byte
	if _, err := io.ReadFull(c, ack[:]); err != nil {
		return err
	}
	if ack[0] != 1 {
		return io.ErrUnexpectedEOF
	}
	return nil
}

// Exercise the real wrappers without the opt-in timing benchmark. A sequence
// of small writes must consume the same budget as a single bulk transfer.
func TestStreamStartup(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			server := startMeterService(t, ctx, testObfsMode{}, echoHandler{}, nil, "127.0.0.1:0", 100, enabled)
			client, err := NewClient(ClientOptions{Context: ctx, Dialer: N.SystemDialer, ServerAddress: server, Password: testPassword, TLSConfig: clientTLS(t, ctx), Congestion: congestion.Options{StreamStartup: enabled}})
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseWithError(io.EOF)
			for _, chunk := range []int{256, 2 * startupBytes} {
				c, err := client.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
				if err != nil {
					t.Fatal(err)
				}
				stream := c.(*clientConn)
				if (stream.startup.remaining == startupBytes) != enabled || stream.startup.over == enabled {
					t.Fatal("startup option not applied")
				}
				for sent := 0; sent < startupBytes; sent += chunk {
					echoOnce(t, c, chunk)
				}
				if stream.startup.remaining != 0 {
					t.Fatal("stream retained startup service")
				}
				echoOnce(t, c, 1)
				if stream.startup.remaining != 0 || !stream.startup.over {
					t.Fatal("startup budget renewed")
				}
				c.Close()
			}
		})
	}
}
