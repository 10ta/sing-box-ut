package hachimi

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/service"
)

func TestReportWants(t *testing.T) {
	const tag = "🇭🇰 <M>"
	some, all := newReportWriter(nil, tag, false), newReportWriter(nil, tag, true)
	for _, test := range []struct {
		line      string
		some, all bool
	}{
		{"INFO[0001] outbound/hachimi[🇭🇰 <M>]: event: open c=1", true, true},
		{"INFO[0001] outbound/🇭🇰 <M>: mambo: 192.0.2.1:1 => 192.0.2.2:2 established in 20ms", true, true},
		{"ERROR[0001] [12 3ms] connection: open connection to example.com:443 using outbound/hachimi[🇭🇰 <M>]: timeout", true, true},
		{"INFO[0001] network: updated default interface wlan0, index 3", true, true},
		{"INFO[0001] outbound/hachimi[🇺🇸 <M>]: event: open c=1", false, true},
		{"INFO[0001] outbound/direct[Direct]: outbound connection to example.com:443", false, true},
		{"INFO[0001] inbound/hachimi[in]: client: phone/0000 #1 outbound/hachimi[🇭🇰 <M>]: event: open c=1", false, false},
	} {
		if some.wants(test.line) != test.some || all.wants(test.line) != test.all {
			t.Errorf("some %v, all %v: %s", some.wants(test.line), all.wants(test.line), test.line)
		}
	}
}

// What it takes to send lines makes no lines to send.
func TestReportWantsNotItsOwn(t *testing.T) {
	writer := newReportWriter(nil, "out", true)
	writer.own = "127.0.0.1:27048"
	if writer.wants("INFO[0001] outbound/anytls[spread]: outbound connection to 127.0.0.1:27048") || !writer.wants("INFO[0001] outbound/anytls[spread]: outbound connection to 127.0.0.1:80") {
		t.Fatal("wrong lines")
	}
}

func TestReportDetourOptions(t *testing.T) {
	client := &option.HTTPClientOptions{Tag: "spread"}
	for name, options := range map[string]*option.HachimiLogReport{
		"no url":      {Name: "phone", HTTPClient: client},
		"no client":   {Name: "phone", URL: "http://127.0.0.1:1/"},
		"not HTTP":    {Name: "phone", HTTPClient: client, URL: "127.0.0.1:1"},
		"no clients":  {Name: "phone", HTTPClient: client, URL: "http://127.0.0.1:1/"},
		"other kinds": {Name: "phone", HTTPClient: client, URL: "ftp://127.0.0.1:1/"},
	} {
		if _, err := newReportDetour(context.Background(), nil, options); err == nil {
			t.Error(name, " accepted")
		}
	}
	for _, options := range []*option.HachimiLogReport{nil, {Name: "phone"}} {
		if detour, err := newReportDetour(context.Background(), nil, options); detour != nil || err != nil {
			t.Error(detour, err)
		}
	}
}

// Nobody but this machine, and who uses a proxy on it, may write to the log.
func TestReportServer(t *testing.T) {
	logger := log.NewNOPFactory().Logger()
	for _, address := range []string{"0.0.0.0:27048", "[::]:27048", "192.0.2.1:27048", "127.0.0.1:0", "127.0.0.1", "localhost:27048"} {
		if _, err := startReportServer(context.Background(), logger, address); err == nil {
			t.Error(address, " accepted")
		}
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := free.Addr().String()
	free.Close()
	server, err := startReportServer(context.Background(), logger, address)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	response, err := http.Get("http://" + address)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatal(response.StatusCode)
	}
}

// The lines come from the log of the process, without colors and whatever its
// level.
func TestReportWriter(t *testing.T) {
	factory := log.NewDefaultFactory(context.Background(), log.Formatter{BaseTime: time.Now()}, io.Discard, "", nil, false)
	factory.SetLevel(log.LevelError)
	var lines []string
	factory.AttachPlatformWriter(newReportWriter(func(_ time.Time, line string) { lines = append(lines, line) }, "out", false))
	if err := factory.Start(); err != nil {
		t.Fatal(err)
	}
	factory.NewLogger("outbound/hachimi[out]").Info("one")
	factory.NewLogger("outbound/out").DebugContext(log.ContextWithNewID(context.Background()), "mambo: two")
	factory.NewLogger("outbound/hachimi[out]").Trace("too much")
	factory.NewLogger("outbound/hachimi[other]").Error("not ours")
	factory.NewLogger("network").Info("three")
	if len(lines) != 3 || lines[0] != "INFO[0000] outbound/hachimi[out]: one" || !strings.HasSuffix(lines[1], "ms] outbound/out: mambo: two") || lines[2] != "INFO[0000] network: three" {
		t.Fatalf("%q", lines)
	}
}

// What waits stays there for the outbound after a restart of the service.
func TestReporterOfOutbound(t *testing.T) {
	options := option.HachimiOutboundOptions{
		ServerOptions: option.ServerOptions{Server: "192.0.2.1", ServerPort: 443},
		LogReport:     &option.HachimiLogReport{Name: "phone"},
	}
	ctx := context.Background()
	if reporter, err := newReporter(ctx, "out", option.HachimiOutboundOptions{}); reporter != nil || err != nil {
		t.Fatal(reporter, err)
	}
	if _, err := newReporter(ctx, "out", options); err == nil {
		t.Fatal("reports without a log")
	}
	start := func() any {
		factory := log.NewDefaultFactory(ctx, log.Formatter{BaseTime: time.Now()}, io.Discard, "", nil, false)
		reporter, err := newReporter(service.ContextWith[log.Factory](ctx, factory), "out", options)
		if err != nil {
			t.Fatal(err)
		}
		return reporter
	}
	before := start()
	if start() != before {
		t.Fatal("the lines from before are lost")
	}
	options.LogReport.Name = "a phone"
	if _, err := newReporter(ctx, "out", options); err == nil {
		t.Fatal("a name with a space")
	}
}
