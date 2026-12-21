package hachimi

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/log"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// Observe UDP payloads including handshake, ACKs and retransmissions, not
// QUIC's inner byte counters. Expose only net.PacketConn in every mode.
type wireMeter struct {
	net.PacketConn
	up, down, upPackets, downPackets atomic.Int64
}

func (m *wireMeter) ReadFrom(p []byte) (int, net.Addr, error) {
	n, a, err := m.PacketConn.ReadFrom(p)
	if n > 0 {
		m.up.Add(int64(n))
		m.upPackets.Add(1)
	}
	return n, a, err
}

func (m *wireMeter) WriteTo(p []byte, a net.Addr) (int, error) {
	n, err := m.PacketConn.WriteTo(p, a)
	if n > 0 {
		m.down.Add(int64(n))
		m.downPackets.Add(1)
	}
	return n, err
}

const meterSize = 8 << 20

type transferHandler struct{ echoHandler }

func (transferHandler) NewConnectionEx(_ context.Context, c net.Conn, _, _ M.Socksaddr, _ N.CloseHandlerFunc) {
	go func() {
		defer c.Close()
		var command [1]byte
		if _, err := io.ReadFull(c, command[:]); err != nil {
			return
		}
		switch command[0] {
		case 'D':
			_, _ = io.Copy(c, bytes.NewReader(make([]byte, meterSize)))
		case 'U':
			if _, err := io.CopyN(io.Discard, c, meterSize); err == nil {
				_, _ = c.Write([]byte{1})
			}
		case 'E':
			_, _ = io.Copy(c, c)
		}
	}()
}

// An opt-in measurement, not a timing assertion. One connection per case.
// HACHIMI_METER=1 go test ... -run '^TestWireMeter$' -v -count=3
func TestWireMeter(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 for local wire measurements")
	}
	for _, mode := range testObfs {
		for _, kind := range []string{"download", "upload", "duplex"} {
			t.Run(mode.name+"/"+kind, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
				defer cancel()
				meter := new(wireMeter)
				server := startTestService(t, ctx, mode, transferHandler{}, func(pc net.PacketConn) net.PacketConn { meter.PacketConn = pc; return meter })
				client, err := NewClient(ClientOptions{
					Context: ctx, Dialer: N.SystemDialer, Logger: log.NewNOPFactory().Logger(), ServerAddress: server,
					GeckoPassword: mode.gecko, MeowPassword: mode.meow,
					ChromeParrot: true, TLSConfig: clientTLS(t, ctx), Password: testPassword,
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
				if err = stream.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
					t.Fatal(err)
				}
				command := map[string]byte{"download": 'D', "upload": 'U', "duplex": 'E'}[kind]
				if _, err = stream.Write([]byte{command}); err != nil {
					t.Fatal(err)
				}
				sent := make(chan error, 1)
				if kind != "download" {
					go func() { _, e := io.Copy(stream, bytes.NewReader(make([]byte, meterSize))); sent <- e }()
				}
				want := int64(meterSize)
				if kind == "upload" {
					want = 1
				}
				if _, err = io.CopyN(io.Discard, stream, want); err != nil {
					t.Fatal(err)
				}
				if kind != "download" {
					if err = <-sent; err != nil {
						t.Fatal(err)
					}
				}
				time.Sleep(60 * time.Millisecond) // include delayed ACKs before closing
				t.Logf("%s %s bytes up=%d down=%d packets=%d/%d", mode.name, kind, meter.up.Load(), meter.down.Load(), meter.upPackets.Load(), meter.downPackets.Load())
			})
		}
	}
}

// Exercise a switch with a writer already running, rather than switching
// between two transfers. Keep a second stream active on the same connection.
func TestUploadAcrossSwitch(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 for migration measurements")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	mode := testObfsMode{meow: "test"}
	server := startTestService(t, ctx, mode, transferHandler{}, nil)
	relay := startRouteRelay(t, server, func(i int) time.Duration {
		if i == 0 {
			return 60 * time.Millisecond
		}
		return 5 * time.Millisecond
	}, nil)
	logs := newTestLogger(t)
	client, err := NewClient(ClientOptions{
		Context: ctx, Dialer: N.SystemDialer, Logger: logs, ServerAddress: relay,
		MeowPassword: mode.meow, Password: testPassword, TLSConfig: clientTLS(t, ctx),
		PathSelection: PathSelectionOptions{Enabled: true, Candidates: 1, ProbeInterval: 100 * time.Millisecond},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseWithError(io.EOF)
	var uploaded atomic.Int64
	switched := make(chan int64, 1)
	client.onPathSwitch = func() {
		select {
		case switched <- uploaded.Load():
		default:
		}
	}
	dial := func(command byte) net.Conn {
		c, err := client.DialConn(ctx, M.ParseSocksaddr("meter.test:80"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		if err = c.SetDeadline(time.Now().Add(24 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err = c.Write([]byte{command}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	upload, interactive := dial('U'), dial('E')
	done := make(chan error, 1)
	go func() {
		block := make([]byte, 32<<10)
		tick := time.NewTicker(15 * time.Millisecond)
		defer tick.Stop()
		for range meterSize / len(block) {
			select {
			case <-ctx.Done():
				done <- ctx.Err()
				return
			case <-tick.C:
			}
			n, err := upload.Write(block)
			if err != nil {
				done <- err
				return
			}
			uploaded.Add(int64(n))
		}
		_, err := io.ReadFull(upload, make([]byte, 1))
		done <- err
	}()
	var maxRTT time.Duration
	var count int
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			select {
			case at := <-switched:
				if at == 0 || at >= meterSize || uploaded.Load() != meterSize {
					t.Fatalf("not a mid-upload switch: %d/%d", at, uploaded.Load())
				}
				t.Logf("switch at %d B; completed %d B; %d interactive echoes, max RTT %v", at, uploaded.Load(), count, maxRTT)
			default:
				t.Fatal("no migration during upload")
			}
			return
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(40 * time.Millisecond):
			maxRTT = max(maxRTT, echoOnce(t, interactive, 64))
			count++
		}
	}
}
