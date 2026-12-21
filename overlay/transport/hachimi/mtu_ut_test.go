package hachimi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/quic-go"
	quicCongestion "github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	qtls "github.com/sagernet/sing-quic"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

func TestMeowAdaptiveOptions(t *testing.T) {
	for _, opts := range []ClientOptions{
		{MeowAdaptiveMTU: true},
		{MeowAdaptiveMTU: true, MeowPassword: "key", ChromeParrot: true},
		{MeowAdaptiveMTU: true, MeowPassword: "key", QUICOptions: qtls.QUICOptions{InitialPacketSize: 1200}},
	} {
		if _, err := NewClient(opts); err == nil {
			t.Fatal("accepted conflicting adaptive settings")
		}
	}
	if _, err := NewService[int](ServiceOptions{MeowPassword: "key", MeowAdaptiveMTU: true, QUICOptions: qtls.QUICOptions{InitialPacketSize: 65536}}); err == nil {
		t.Fatal("accepted overflowing initial size")
	}
	ctx := context.Background()
	for _, opts := range []ClientOptions{
		{PathSelection: PathSelectionOptions{Enabled: true}},
		{ServerPorts: []string{"3000:3001"}},
		{QUICOptions: qtls.QUICOptions{DisablePathMTUDiscovery: true}},
	} {
		opts.MeowPassword = "key"
		opts.MeowAdaptiveMTU = true
		opts.TLSConfig = clientTLS(t, ctx)
		client, err := NewClient(opts)
		if err != nil {
			t.Fatal(err)
		}
		if !client.quicConfig.DisablePathMTUDiscovery || client.quicConfig.InitialPacketSize != 1200 {
			t.Fatal("restricted path must stay at the QUIC floor")
		}
	}
	for _, disabled := range []bool{false, true} {
		cfg := &quic.Config{DisablePathMTUDiscovery: disabled}
		var cc congestion.Options
		configureMeow(cfg, &cc, true)
		if cfg.InitialPacketSize != 1200 || cfg.DisablePathMTUDiscovery != disabled || cc.DatagramOverhead != 36 {
			t.Fatal("wrong discovery or wire budget")
		}
	}
	for _, server := range []bool{false, true} {
		codec := meowTransportCodec("key", server, true)
		if int(quicCongestion.MaxPacketBufferSize)-codec.Overhead() != meowMaxPacket || codec.MaxDatagramSize() != 1392 || !codec.OneToOne() {
			t.Fatal("incorrect probe ceiling")
		}
	}
}

// Inspect encoded UDP payloads independently of QUIC's inner size estimates.
type mtuObserver struct {
	net.PacketConn
	up, down atomic.Int64
}

func recordMax(m *atomic.Int64, n int) {
	for old := m.Load(); int64(n) > old; old = m.Load() {
		if m.CompareAndSwap(old, int64(n)) {
			return
		}
	}
}

func (o *mtuObserver) ReadFrom(p []byte) (int, net.Addr, error) {
	n, a, err := o.PacketConn.ReadFrom(p)
	recordMax(&o.up, n)
	return n, a, err
}

func (o *mtuObserver) WriteTo(p []byte, a net.Addr) (int, error) {
	recordMax(&o.down, len(p))
	return o.PacketConn.WriteTo(p, a)
}

func TestMeowAdaptiveMTU(t *testing.T) {
	for _, address := range []string{"127.0.0.1:0", "[::1]:0"} {
		if address == "[::1]:0" {
			pc, err := net.ListenPacket("udp6", address)
			if err != nil {
				t.Logf("IPv6 unavailable: %v", err)
				continue
			}
			pc.Close()
		}
		for _, limit := range []int{1235, 1236, 1300, 1391, 1392} {
			t.Run(fmt.Sprintf("%s/%d", address, limit), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
				defer cancel()
				mode := adaptiveMode
				ceiling := &payloadCeiling{limit: limit}
				observed := new(mtuObserver)
				server := startTestServiceAt(t, ctx, mode, echoHandler{}, func(pc net.PacketConn) net.PacketConn {
					ceiling.PacketConn = pc
					observed.PacketConn = ceiling
					return observed
				}, address)
				client, err := NewClient(ClientOptions{
					Context: ctx, Dialer: N.SystemDialer, ServerAddress: server, Password: testPassword,
					TLSConfig: clientTLS(t, ctx), MeowPassword: mode.meow, MeowAdaptiveMTU: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				defer client.CloseWithError(io.EOF)
				if limit < 1236 {
					attempt, stop := context.WithTimeout(ctx, 500*time.Millisecond)
					defer stop()
					if _, err = client.offer(attempt); !errors.Is(err, context.DeadlineExceeded) || ceiling.drops.Load() == 0 {
						t.Fatalf("below QUIC floor: err=%v drops=%d", err, ceiling.drops.Load())
					}
					return
				}
				c, err := client.DialConn(ctx, M.ParseSocksaddr("mtu.test:80"))
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				if err = c.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
					t.Fatal(err)
				}
				for range 12 {
					echoOnce(t, c, 64<<10)
					time.Sleep(5 * time.Millisecond)
				}
				checkLargeUDP(t, ctx, client)
				up, down, drops := observed.up.Load(), observed.down.Load(), ceiling.drops.Load()
				t.Logf("UDP limit=%d peak delivered up=%d peak attempted down=%d drops=%d", limit, up, down, drops)
				if up > int64(limit) || down > 1392 || up < 1236 || down < 1236 {
					t.Fatal("wrong datagram budget")
				}
				if limit == 1392 && (drops != 0 || (runtime.GOOS == "linux" && (up <= 1236 || down <= 1236))) {
					t.Fatal("did not grow safely on a wide path")
				}
			})
		}
	}
}

func checkLargeUDP(t *testing.T, ctx context.Context, client *Client) {
	t.Helper()
	pc, err := client.ListenPacket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	data := bytes.Repeat([]byte("abcdefgh"), 512)
	reply := make([]byte, len(data)+1)
	for range 3 {
		if _, err = pc.WriteTo(data, M.ParseSocksaddr("192.0.2.1:53")); err != nil {
			t.Fatal(err)
		}
		pc.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		n, _, err := pc.ReadFrom(reply)
		if err == nil {
			if !bytes.Equal(reply[:n], data) {
				t.Fatal("fragmented datagram differs")
			}
			return
		}
	}
	t.Fatal("no fragmented UDP echo")
}

func TestMeowMTUMixedPeers(t *testing.T) {
	for _, serverAdaptive := range []bool{false, true} {
		t.Run(fmt.Sprintf("server=%t", serverAdaptive), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			mode := adaptiveMode
			mode.adaptive = serverAdaptive
			server := startService(t, ctx, mode)
			client, err := NewClient(ClientOptions{Context: ctx, Dialer: N.SystemDialer, ServerAddress: server, Password: testPassword, TLSConfig: clientTLS(t, ctx), MeowPassword: mode.meow, MeowAdaptiveMTU: !serverAdaptive})
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseWithError(io.EOF)
			checkEcho(t, ctx, client)
		})
	}
}
