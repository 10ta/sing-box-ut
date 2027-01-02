package hachimi

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/sagernet/sing-box/option"
)

// No log to attach to: with records the reporter must not ask for one, or the
// lines of the log would go along.
func TestEvidenceOptions(t *testing.T) {
	client := func(trace bool, report option.HachimiLogReport) option.HachimiOutboundOptions {
		report.Evidence = true
		return option.HachimiOutboundOptions{HachimiTrace: trace, Password: "one", LogReport: &report}
	}
	for name, options := range map[string]option.HachimiOutboundOptions{
		"no trace": client(false, option.HachimiLogReport{}),
		"all":      client(true, option.HachimiLogReport{All: true}),
		"url":      client(true, option.HachimiLogReport{URL: "http://127.0.0.1:1/"}),
		"client":   client(true, option.HachimiLogReport{HTTPClient: &option.HTTPClientOptions{Tag: "spread"}}),
	} {
		if _, err := newReporter(context.Background(), "out", options); err == nil {
			t.Error(name, " accepted")
		}
	}
	good := client(true, option.HachimiLogReport{Name: "phone"})
	first, err := newReporter(context.Background(), "out", good)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := newReporter(context.Background(), "out", good); again != first {
		t.Error("a restart loses what has not been sent")
	}
	good.Password = "other"
	if other, _ := newReporter(context.Background(), "out", good); other == first {
		t.Error("another password gets the records made for the first")
	}

	path := filepath.Join(t.TempDir(), "evidence.jsonl")
	if _, err = newEvidence(context.Background(), option.HachimiInboundOptions{EvidenceFile: path}); err == nil {
		t.Error("a file without hachimi_trace accepted")
	}
	one, err := newEvidence(context.Background(), option.HachimiInboundOptions{EvidenceFile: path, HachimiTrace: true})
	if err != nil {
		t.Fatal(err)
	}
	if two, _ := newEvidence(context.Background(), option.HachimiInboundOptions{EvidenceFile: path, HachimiTrace: true}); one != two {
		t.Error("the two inbounds of a pair write on their own")
	}
	if none, err := newEvidence(context.Background(), option.HachimiInboundOptions{}); none != nil || err != nil {
		t.Error(none, err)
	}
}
