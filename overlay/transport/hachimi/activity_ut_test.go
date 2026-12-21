package hachimi

import (
	"context"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// Observe actual writes on candidate sockets, independently of the logger and
// selector. The handshake socket is the first dial; the others start as probes.
type probeDialer struct {
	N.Dialer
	dials, probes atomic.Int64
	failAfter     int64
}

func (d *probeDialer) DialContext(ctx context.Context, network string, address M.Socksaddr) (net.Conn, error) {
	c, err := d.Dialer.DialContext(ctx, network, address)
	if err != nil || d.dials.Add(1) == 1 {
		return c, err
	}
	return &probeConn{c, d}, nil
}

type probeConn struct {
	net.Conn
	dialer *probeDialer
}

func (c *probeConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 && c.dialer.probes.Add(1) == c.dialer.failAfter {
		_ = c.Conn.Close()
	}
	return n, err
}

// Run the full idle interval on real sockets. Margin rules out migration on
// loopback so candidate writes cannot be confused with application data.
func TestPathActivity(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 for real-time idle tests")
	}
	for _, kind := range []string{"upload", "sparse", "idle-resume"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
			defer cancel()
			server := startTestService(t, ctx, testObfsMode{}, transferHandler{}, nil)
			d := &probeDialer{Dialer: N.SystemDialer}
			client, err := NewClient(ClientOptions{
				Context: ctx, Dialer: d, ServerAddress: server, Password: testPassword, TLSConfig: clientTLS(t, ctx),
				PathSelection: PathSelectionOptions{Enabled: true, Candidates: 1, ProbeInterval: 200 * time.Millisecond, Margin: time.Second},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseWithError(io.EOF)
			stream, err := client.DialConn(ctx, M.ParseSocksaddr("meter.test:80"))
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			deadline, _ := ctx.Deadline()
			if err = stream.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			switch kind {
			case "upload":
				if _, err = stream.Write([]byte{'U'}); err != nil {
					t.Fatal(err)
				}
			case "sparse":
				if _, err = stream.Write([]byte{'E'}); err != nil {
					t.Fatal(err)
				}
			}
			// Give idle detection two extra seconds to settle. Compare actual
			// candidate writes before the server can send its one-byte receipt.
			const blockSize = 32 << 10
			const spacing = 140 * time.Millisecond
			const checkAt = int((pathIdleAfter + 2*time.Second) / spacing)
			const blocks = meterSize / blockSize // 35.84 s
			block := make([]byte, blockSize)
			var before int64
			for i := range blocks {
				time.Sleep(time.Until(start.Add(time.Duration(i+1) * spacing)))
				if i == checkAt {
					before = d.probes.Load()
					if before == 0 {
						t.Fatal("no initial probes")
					}
				}
				if i == blocks-1 {
					count := d.probes.Load() - before
					t.Logf("candidate writes in final %v: %d", time.Duration(blocks-1-checkAt)*spacing, count)
					if kind == "idle-resume" {
						if count != 0 {
							t.Fatalf("probes kept themselves alive: %d", count)
						}
					} else if count < 2 {
						t.Fatalf("probing stopped during %s", kind)
					}
				}
				switch kind {
				case "upload":
					if _, err = stream.Write(block); err != nil {
						t.Fatal(err)
					}
				case "sparse":
					if i%50 == 0 {
						echoOnce(t, stream, 1)
					}
				}
			}
			if kind == "upload" {
				var ack [1]byte
				if _, err = io.ReadFull(stream, ack[:]); err != nil || ack[0] != 1 {
					t.Fatalf("missing upload receipt: %v", err)
				}
			}
			if kind == "idle-resume" {
				pc, err := client.ListenPacket(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer pc.Close()
				udpEchoOnce(t, pc)
				until := time.Now().Add(2 * time.Second)
				for d.probes.Load() == before && time.Now().Before(until) {
					time.Sleep(20 * time.Millisecond)
				}
				if d.probes.Load() == before {
					t.Fatal("no probe after UDP resumed")
				}
			}
		})
	}
}

func TestPathActivityWindow(t *testing.T) {
	now := time.Now()
	s := pathSelector{activity: new(pathActivity), lastTraffic: now}
	if !s.active(now.Add(pathIdleAfter)) || s.active(now.Add(pathIdleAfter+time.Nanosecond)) {
		t.Fatal("wrong idle boundary")
	}
	now = now.Add(time.Minute)
	if s.activity.admit(0) != 0 || s.active(now) {
		t.Fatal("no progress kept probes running")
	}
	for range 10 {
		if s.activity.admit(1) != 1 || !s.active(now) {
			t.Fatal("failed to admit traffic or resume")
		}
		now = now.Add(10 * time.Second)
	}
	if s.active(now.Add(pathIdleAfter)) {
		t.Fatal("old activity counted twice")
	}
}
