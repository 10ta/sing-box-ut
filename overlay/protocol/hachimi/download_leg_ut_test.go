package hachimi

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/hachimi"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	"github.com/sagernet/sing/common/json"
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
	capMbps = 0
	if o := apply(); o.Congestion.Limiter != nil {
		t.Fatal("an explicit 0 keeps a cap")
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

// The three fields of before mean what they did, and nothing unknown passes.
func TestDownloadLegJSON(t *testing.T) {
	decode := func(text string) (d option.HachimiDownloadOptions, err error) {
		err = json.UnmarshalDisallowUnknownFields([]byte(text), &d)
		return
	}
	old, err := decode(`{"server": "192.0.2.1", "server_port": 8443, "mambo": true}`)
	if err != nil || old != (option.HachimiDownloadOptions{Server: "192.0.2.1", ServerPort: 8443, Mambo: true}) {
		t.Fatalf("%+v, %v", old, err)
	}
	zero, err := decode(`{"server_port": 8443, "max_mbps": 0, "dialer": {"detour": "other"}}`)
	if err != nil || zero.MaxMbps == nil || *zero.MaxMbps != 0 || zero.HandshakePorts != nil || zero.Dialer.Detour.Tag != "other" {
		t.Fatalf("%+v, %v", zero, err)
	}
	for _, bad := range []string{`{"server_port": 1, "password": "x"}`, `{"server_port": 1, "download": {}}`, `{"server_port": 1, "obfs": {"kind": "meow"}}`} {
		if _, err := decode(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestDownloadLegDialer(t *testing.T) {
	through := func(tag string) option.DialerOptions {
		return option.DialerOptions{Detour: option.OutboundReference{Tag: tag}}
	}
	for _, test := range []struct {
		upload, download string
		own              bool
		want             []string
	}{
		{"", "", false, nil},
		{"a", "", false, []string{"a"}},
		{"a", "", true, []string{"a"}},
		{"", "b", true, []string{"b"}},
		{"a", "b", true, []string{"a", "b"}},
		{"a", "a", true, []string{"a"}},
	} {
		options := option.HachimiOutboundOptions{DialerOptions: through(test.upload), Download: new(option.HachimiDownloadOptions)}
		if test.own {
			dialer := through(test.download)
			options.Download.Dialer = &dialer
		}
		if got := dependencies(options); !slices.Equal(got, test.want) {
			t.Errorf("%+v: %v", test, got)
		}
	}
	_, err := downloadOptions(context.Background(), option.HachimiOutboundOptions{Download: &option.HachimiDownloadOptions{
		ServerPort: 1, Dialer: &option.DialerOptions{Mambo: true},
	}})
	if err == nil || !strings.Contains(err.Error(), "download.mambo") {
		t.Fatal("two places for mambo: ", err)
	}
}
