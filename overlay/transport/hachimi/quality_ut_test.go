package hachimi

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/reroute"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// forwardHandler connects every stream to one address.
type forwardHandler struct {
	echoHandler
	address M.Socksaddr
}

func (h forwardHandler) NewConnectionEx(ctx context.Context, conn net.Conn, source M.Socksaddr, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
	go func() {
		defer conn.Close()
		target, err := N.SystemDialer.DialContext(ctx, N.NetworkTCP, h.address)
		if err != nil {
			return
		}
		defer target.Close()
		go io.Copy(target, conn)
		_, _ = io.Copy(conn, target)
	}()
}

type socketCounter struct {
	N.Dialer
	sockets atomic.Int32
}

func (d *socketCounter) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	d.sockets.Add(1)
	return d.Dialer.DialContext(ctx, network, destination)
}

// testedOutbound is what a group tests.
type testedOutbound struct {
	adapter.Outbound
	*Client
}

func (o testedOutbound) MultiplexEnabled() bool { return true }

func (o testedOutbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	return o.DialConn(ctx, destination)
}

func (o testedOutbound) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	return o.Client.ListenPacket(ctx)
}

// A quality test of a node that is not in use takes the source ports of one
// connection, or pair, whatever the number of samples, and leaves none open.
func TestQualityTestPorts(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer site.Close()
	for name, connections := range map[string]int{"both": 1, "split": 2} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			logs := newTestLogger(t)
			server := startServiceWith(t, ctx, nil, "127.0.0.1:0", ServiceOptions{
				Logger: logs, Trace: true, MeowPassword: fecMode.meow, MeowFEC: true,
				Handler:    forwardHandler{address: M.ParseSocksaddr(site.Listener.Addr().String())},
				Congestion: congestion.Options{Limiter: congestion.NewRateLimiter(12_500_000)},
			})
			dialer := &socketCounter{Dialer: N.SystemDialer}
			options := tracedOptions(t, ctx, fecMode, server, nil)
			options.Dialer = dialer
			options.HandshakePorts = 3
			options.PathSelection = PathSelectionOptions{} // it opens sockets of its own
			if connections == 2 {
				options.Download = &DownloadOptions{Dialer: dialer, ServerAddress: server}
			}
			client := startClient(t, options)
			client.SetKeepIdleConnections(false)

			result, ok := reroute.Measure(ctx, site.URL, testedOutbound{Client: client}, 6)
			if !ok || result.Samples != 6 || result.Failures != 0 {
				t.Fatalf("result %+v ok %v", result, ok)
			}
			if opened := logs.count("event: open"); opened != connections {
				t.Errorf("%d connections for 6 samples, want %d", opened, connections)
			}
			if sockets := int(dialer.sockets.Load()); sockets > 3*connections {
				t.Errorf("%d source ports for 6 samples, want %d at most", sockets, 3*connections)
			}
			for range 100 {
				if logs.count("event: close") == connections {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Error("the connection was left open")
		})
	}
}
