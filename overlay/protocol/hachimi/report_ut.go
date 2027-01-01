package hachimi

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/hachimi"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/service"
)

// reporters outlive the outbounds: when the service restarts within one
// process, as in the apps, the lines from before go to the server too.
var reporters sync.Map // of *hachimi.Reporter

var reportGroups sync.Map // by name, of *hachimi.ReportGroup

type reporterKey struct {
	tag, name, server string
}

// newReporter has the lines of this process go to the server of an outbound;
// nil without log_report.
func newReporter(ctx context.Context, tag string, options option.HachimiOutboundOptions) (*hachimi.Reporter, error) {
	if options.LogReport == nil {
		return nil, nil
	}
	err := hachimi.CheckReportName(options.LogReport.Name)
	if err != nil {
		return nil, E.Cause(err, "log_report")
	}
	factory := service.FromContext[log.Factory](ctx)
	if factory == nil {
		return nil, E.New("log_report: no log to report")
	}
	key := reporterKey{tag, options.LogReport.Name, options.ServerOptions.Build().String()}
	kept, _ := reporters.LoadOrStore(key, hachimi.NewReporter(options.LogReport.Name))
	reporter := kept.(*hachimi.Reporter)
	var group *hachimi.ReportGroup
	if options.LogReport.AnyServer {
		shared, _ := reportGroups.LoadOrStore(options.LogReport.Name, new(hachimi.ReportGroup))
		group = shared.(*hachimi.ReportGroup)
	}
	reporter.SetGroup(group)
	factory.AttachPlatformWriter(newReportWriter(reporter.Add, tag, options.LogReport.All))
	return reporter, nil
}

// reportWriter picks lines from the log of the whole process. That way it also
// sees those of the dialer, of the connection manager and, on Android, of the
// root process. The configured log level does not apply.
type reportWriter struct {
	add   func(at time.Time, line string)
	all   bool
	marks []string
}

func newReportWriter(add func(at time.Time, line string), tag string, all bool) *reportWriter {
	return &reportWriter{add: add, all: all, marks: []string{
		"[" + tag + "]",         // its own, and errors that name it
		"outbound/" + tag + ":", // its dialer
		"outbound " + tag + " ", // tests of its group
		"] network: ",
	}}
}

var (
	logColor = regexp.MustCompile("\x1b\\[[0-9;]*m")

	// What this process logs for clients of its own stays here: two servers
	// that report to each other would send it back and forth.
	clientMark = "]: client: "
)

func (w *reportWriter) WriteMessage(level log.Level, message string) {
	if level > log.LevelDebug || !w.wants(message) {
		return
	}
	w.add(time.Now(), logColor.ReplaceAllString(message, ""))
}

func (w *reportWriter) wants(message string) bool {
	if strings.Contains(message, clientMark) {
		return false
	}
	if w.all {
		return true
	}
	for _, mark := range w.marks {
		if strings.Contains(message, mark) {
			return true
		}
	}
	return false
}
