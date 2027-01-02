package hachimi

import (
	"context"
	"testing"
	"time"

	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/hachimi"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
)

func TestDownloadLegSettings(t *testing.T) {
	d := &option.HachimiDownloadOptions{ServerPort: 8000}
	base := option.HachimiOutboundOptions{
		Download: d, MaxMbps: 12, HandshakePorts: 2,
		Obfs:          &option.HachimiObfs{Type: "meow", Password: "up", FEC: true},
		PathSelection: &option.HachimiPathSelection{Enabled: true, Candidates: 1},
	}
	shared := congestion.NewRateLimiter(1500000)
	apply := func() hachimi.ClientOptions {
		t.Helper()
		var target hachimi.DownloadOptions
		if err := configureDownloadLeg(context.Background(), nil, base, &target); err != nil {
			t.Fatal(err)
		}
		o := hachimi.ClientOptions{Password: "identity", Congestion: congestion.Options{Limiter: shared}}
		target.Configure(&o)
		if o.Password != "identity" || !o.MeowFEC || !o.PathSelection.Enabled {
			t.Fatal("lost identity, FEC or paths")
		}
		return o
	}
	if o := apply(); o.Congestion.Limiter != shared || o.HandshakePorts != 2 || o.MeowPassword != "up" {
		t.Fatal("default inheritance")
	}
	ports, capMbps := 3, 18
	d.HandshakePorts = &ports
	d.Obfs = &option.HachimiObfs{Type: "meow", Password: "down", FEC: true}
	d.PathSelection = &option.HachimiPathSelection{Enabled: true, Margin: 30 * 1000000}
	if o := apply(); o.HandshakePorts != 3 || o.MeowPassword != "down" || o.PathSelection.Margin != 30*time.Millisecond || o.Congestion.Limiter != shared {
		t.Fatal("replacement")
	}
	d.MaxMbps = &capMbps
	if o := apply(); o.Congestion.Limiter == nil || o.Congestion.Limiter == shared {
		t.Fatal("expected independent limiter")
	}
	if base.Obfs.Password != "up" || base.PathSelection.Candidates != 1 || base.HandshakePorts != 2 {
		t.Fatal("mutated upload")
	}
}

func TestDownloadLegValidation(t *testing.T) {
	zero, negative := 0, -1
	for _, d := range []option.HachimiDownloadOptions{
		{HandshakePorts: &zero}, {MaxMbps: &negative},
		{TLS: &option.OutboundTLSOptions{}},
		{Obfs: &option.HachimiObfs{Type: "meow", Password: "x", FEC: true, AdaptiveMTU: true}},
	} {
		base := option.HachimiOutboundOptions{Download: &d}
		if configureDownloadLeg(context.Background(), nil, base, new(hachimi.DownloadOptions)) == nil {
			t.Fatal("bad download accepted")
		}
	}
}
