package hachimi

import (
	"context"
	"os"
	"path/filepath"
	"sync"

	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/hachimi"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/service/filemanager"
)

// newEvidenceReporter is newReporter for records. The log is not touched.
func newEvidenceReporter(tag string, options option.HachimiOutboundOptions) (*hachimi.Reporter, error) {
	report := options.LogReport
	switch {
	case !options.HachimiTrace:
		return nil, E.New("log_report: evidence needs hachimi_trace")
	case report.All || report.HTTPClient != nil || report.URL != "":
		return nil, E.New("log_report: evidence goes without all, http_client and url")
	}
	key := reporterKey{tag: tag, server: options.ServerOptions.Build().String(), evidence: true, password: options.Password}
	if kept, loaded := reporters.Load(key); loaded {
		return kept.(*hachimi.Reporter), nil
	}
	kept, _ := reporters.LoadOrStore(key, hachimi.NewEvidenceReporter(C.Version))
	return kept.(*hachimi.Reporter), nil
}

func carrier(mambo bool) string {
	if mambo {
		return "mambo"
	}
	return "udp"
}

// evidences outlive the inbounds, as reporters do the outbounds: one for each
// file.
var evidences sync.Map // of *hachimi.Evidence

// newEvidence returns nil without evidence_file.
func newEvidence(ctx context.Context, options option.HachimiInboundOptions) (*hachimi.Evidence, error) {
	if options.EvidenceFile == "" {
		return nil, nil
	}
	if !options.HachimiTrace {
		return nil, E.New("evidence_file needs hachimi_trace")
	}
	path, err := filepath.Abs(filemanager.BasePath(ctx, os.ExpandEnv(options.EvidenceFile)))
	if err != nil {
		return nil, E.Cause(err, "evidence_file")
	}
	kept, _ := evidences.LoadOrStore(path, hachimi.NewEvidence(path, C.Version))
	return kept.(*hachimi.Evidence), nil
}
