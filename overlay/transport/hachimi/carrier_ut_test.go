package hachimi

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	N "github.com/sagernet/sing/common/network"
)

func TestCarrierIsolation(t *testing.T) {
	c := &Client{meowPassword: fecMode.meow}
	c.congestion.Limiter = congestion.NewRateLimiter(1000000)
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	if plain, fec := c.wrapCarrier(left); plain != left || fec != nil {
		t.Fatal("changed the concrete socket without FEC")
	}
	c.meowFEC = true
	var previous *fecClientConn
	for range 2 {
		udp, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9})
		if err != nil {
			t.Fatal(err)
		}
		wrapped, fec := c.wrapCarrier(udp)
		t.Cleanup(func() { wrapped.Close() })
		if fec == nil || wrapped != fec || fec.limiter != c.congestion.Limiter || c.packetCodec() != nil {
			t.Fatal("FEC not attached once with the correct limiter")
		}
		if previous != nil && (previous == fec || previous.codec == fec.codec || previous.sender == fec.sender) {
			t.Fatal("shared per-path state")
		}
		previous = fec
	}
}

func TestSplitCarrierPaths(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	a, b := startService(t, ctx, fecMode), startService(t, ctx, fecMode)
	c, err := NewClient(ClientOptions{
		Context: ctx, Logger: newTestLogger(t), Dialer: N.SystemDialer, ServerAddress: a,
		Password: testPassword, MeowPassword: fecMode.meow, MeowFEC: true, TLSConfig: clientTLS(t, ctx),
		PathSelection: PathSelectionOptions{Enabled: true, Candidates: 1}, ChromeParrot: true,
		HandshakePorts: 2, Download: &DownloadOptions{Dialer: N.SystemDialer, ServerAddress: b},
		Congestion: congestion.Options{Limiter: congestion.NewRateLimiter(12500000)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseWithError(io.EOF)
	checkEcho(t, ctx, c)
	up, down := currentPair(t, c)
	if up.activity == nil || down.activity == nil || up.activity == down.activity {
		t.Fatal("independent path activity missing")
	}
	u, d := fecStatsOf(up.rawConn), fecStatsOf(down.rawConn)
	if u == nil || d == nil || u == d || u.SourcesSent.Load() == 0 || d.SourcesReceived.Load() == 0 {
		t.Fatal("expected distinct active FEC state on the two legs")
	}
}
