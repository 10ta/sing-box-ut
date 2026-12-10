package group

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/urltest"
	"github.com/sagernet/sing-box/log"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// fakeOutboundUT dials the test server whatever the destination, after
// waiting for release (nil: at once).
type fakeOutboundUT struct {
	tag     string
	server  string
	release chan struct{}
}

func (o *fakeOutboundUT) Type() string           { return "fake" }
func (o *fakeOutboundUT) Tag() string            { return o.tag }
func (o *fakeOutboundUT) Network() []string      { return []string{N.NetworkTCP} }
func (o *fakeOutboundUT) Dependencies() []string { return nil }

func (o *fakeOutboundUT) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	if o.release != nil {
		select {
		case <-o.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", o.server)
}

func (o *fakeOutboundUT) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	return nil, net.ErrClosed
}

func TestURLTestOutboundsUTStoresEachResult(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	address := server.Listener.Addr().String()
	release := make(chan struct{})
	fast := &fakeOutboundUT{tag: "fast", server: address}
	slow := &fakeOutboundUT{tag: "slow", server: address, release: release}
	history := urltest.NewHistoryStorage()
	done := make(chan struct{})
	go func() {
		URLTestOutboundsUT(context.Background(), nil, history, log.NewNOPFactory().Logger(), []adapter.Outbound{slow, fast}, server.URL)
		close(done)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for history.LoadURLTestHistory("fast") == nil {
		if time.Now().After(deadline) {
			t.Fatal("the fast member's result waited for the slow member")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if history.LoadURLTestHistory("slow") != nil {
		t.Fatal("slow member stored before it answered")
	}
	select {
	case <-done:
		t.Fatal("returned before the slow member answered")
	default:
	}
	close(release)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("did not return after the slow member answered")
	}
	if history.LoadURLTestHistory("slow") == nil {
		t.Fatal("slow member not stored")
	}
}

func TestURLTestOutboundsUTDeletesFailure(t *testing.T) {
	history := urltest.NewHistoryStorage()
	history.StoreURLTestHistory("dead", &adapter.URLTestHistory{Time: time.Now(), Delay: 1})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close() // nothing listens there now: the dial fails
	dead := &fakeOutboundUT{tag: "dead", server: address}
	URLTestOutboundsUT(context.Background(), nil, history, log.NewNOPFactory().Logger(), []adapter.Outbound{dead}, "http://"+address+"/")
	if history.LoadURLTestHistory("dead") != nil {
		t.Fatal("failed member kept its old result")
	}
}
