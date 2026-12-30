package hachimi

import (
	"context"
	"io"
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
