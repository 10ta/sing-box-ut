//go:build linux

package hachimi

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// Fixed documentation-prefix addresses in the isolated network lab only.
func TestTunnelLab(t *testing.T) {
	role := os.Getenv("HACHIMI_ISOLATED_LAB")
	if role != "server" && role != "client" {
		t.Skip("requires isolated tunnel lab")
	}
	if _, err := net.InterfaceByName("lab1"); err != nil {
		t.Fatal("missing isolated lab interface")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	for family, host := range []string{"192.0.2.2", "[2001:db8:1::2]"} {
		for index, mode := range append(testObfs, adaptiveMode) {
			endpoint := fmt.Sprintf("%s:%d", host, 23000+family*10+index)
			if role == "server" {
				startTestServiceAt(t, ctx, mode, transferHandler{}, nil, endpoint)
				continue
			}
			t.Run(endpoint+"/"+mode.name, func(t *testing.T) {
				const trials = 3
				success := 0
				var client *Client
				for range trials {
					peer, err := NewClient(ClientOptions{
						Context: ctx, Dialer: N.SystemDialer, ServerAddress: M.ParseSocksaddr(endpoint),
						Password: testPassword, TLSConfig: clientTLS(t, ctx),
						GeckoPassword: mode.gecko, MeowPassword: mode.meow, MeowAdaptiveMTU: mode.adaptive,
						Congestion: congestion.Options{Limiter: congestion.NewRateLimiter(6_000_000 / 8)},
					})
					if err != nil {
						t.Fatal(err)
					}
					attempt, stop := context.WithTimeout(ctx, 1300*time.Millisecond)
					_, err = peer.offer(attempt)
					stop()
					if err != nil {
						peer.CloseWithError(io.EOF)
						t.Logf("auth: %v", err)
						continue
					}
					success++
					if client != nil {
						client.CloseWithError(io.EOF)
					}
					client = peer
				}
				t.Logf("%s mode=%s auth=%d/%d", endpoint, mode.name, success, trials)
				if client == nil {
					t.Log("no transfer on this path")
					return
				}
				defer client.CloseWithError(io.EOF)
				c := meterStream(t, ctx, client, 'E')
				echoOnce(t, c, 64)
				upload, err := client.DialConn(ctx, M.ParseSocksaddr("bulk.test:80"))
				if err != nil {
					t.Fatal(err)
				}
				defer upload.Close()
				if err = upload.SetDeadline(time.Now().Add(25 * time.Second)); err != nil {
					t.Fatal(err)
				}
				payload := make([]byte, bulkStreamSize)
				start := time.Now()
				type receipt struct {
					end time.Time
					err error
				}
				done := make(chan receipt, 1)
				go func() { err := runBulk(upload, "upload", payload); done <- receipt{time.Now(), err} }()
				var samples []time.Duration
				var ends []time.Time
				tick := time.NewTicker(20 * time.Millisecond)
				defer tick.Stop()
				for {
					select {
					case r := <-done:
						if r.err != nil {
							t.Fatal(r.err)
						}
						end := r.end
						for len(ends) > 0 && ends[len(ends)-1].After(end) {
							ends = ends[:len(ends)-1]
							samples = samples[:len(samples)-1]
						}
						if len(samples) == 0 {
							t.Fatal("no loaded samples")
						}
						t.Logf("%s mode=%s goodput=%.3f p99=%s interval=%d/%d", endpoint, mode.name, bulkStreamSize*8e-6/end.Sub(start).Seconds(), meterP99(samples), start.UnixNano(), end.UnixNano())
						return
					case <-tick.C:
						samples = append(samples, echoOnce(t, c, 64))
						ends = append(ends, time.Now())
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
				}
			})
		}
	}
	if role == "server" {
		fmt.Println("lab ready")
		var b [1]byte
		_, _ = os.Stdin.Read(b[:])
	}
}
