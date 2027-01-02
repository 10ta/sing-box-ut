package hachimi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/hachimi"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/service"
)

// reporters outlive the outbounds: when the service restarts within one
// process, as in the apps, the lines from before go to the server too.
var reporters sync.Map // of *hachimi.Reporter

type reporterKey struct {
	tag, name, server string

	// Records do not go to whom they were not made for.
	evidence bool
	password string
}

// newReporter has the lines of this process go to the server of an outbound;
// nil without log_report.
func newReporter(ctx context.Context, tag string, options option.HachimiOutboundOptions) (*hachimi.Reporter, error) {
	if options.LogReport == nil {
		return nil, nil
	}
	if options.LogReport.Evidence {
		return newEvidenceReporter(tag, options)
	}
	err := hachimi.CheckReportName(options.LogReport.Name)
	if err != nil {
		return nil, E.Cause(err, "log_report")
	}
	factory := service.FromContext[log.Factory](ctx)
	if factory == nil {
		return nil, E.New("log_report: no log to report")
	}
	key := reporterKey{tag: tag, name: options.LogReport.Name, server: options.ServerOptions.Build().String()}
	kept, _ := reporters.LoadOrStore(key, hachimi.NewReporter(options.LogReport.Name))
	reporter := kept.(*hachimi.Reporter)
	writer := newReportWriter(reporter.Add, tag, options.LogReport.All)
	if link, err := url.Parse(options.LogReport.URL); err == nil {
		writer.own = link.Host
	}
	factory.AttachPlatformWriter(writer)
	return reporter, nil
}

// reportDetour is the way lines take while the outbound does not work.
type reportDetour struct {
	transport http.RoundTripper
	url       string
}

// newReportDetour returns nil without http_client.
func newReportDetour(ctx context.Context, logger log.ContextLogger, options *option.HachimiLogReport) (*reportDetour, error) {
	if options == nil || options.HTTPClient == nil && options.URL == "" {
		return nil, nil
	}
	if options.HTTPClient == nil || options.URL == "" {
		return nil, E.New("log_report: http_client and url go together")
	}
	link, err := url.Parse(options.URL)
	if err != nil {
		return nil, E.Cause(err, "log_report: url")
	}
	if link.Scheme != "http" && link.Scheme != "https" || link.Host == "" {
		return nil, E.New("log_report: url: not an HTTP address: ", options.URL)
	}
	manager := service.FromContext[adapter.HTTPClientManager](ctx)
	if manager == nil {
		return nil, E.New("log_report: no HTTP clients")
	}
	transport, err := manager.ResolveTransport(ctx, logger, *options.HTTPClient)
	if err != nil {
		return nil, E.Cause(err, "log_report: http_client")
	}
	return &reportDetour{transport, options.URL}, nil
}

// startReportServer takes lines at address, which has to be a loopback one:
// whoever reaches it can write to the log.
func startReportServer(ctx context.Context, logger log.ContextLogger, address string) (*http.Server, error) {
	endpoint, err := netip.ParseAddrPort(address)
	if err != nil || !endpoint.Addr().IsLoopback() || endpoint.Port() == 0 {
		return nil, E.New("log_report_listen: not a loopback address and port: ", address)
	}
	var config net.ListenConfig
	listener, err := config.Listen(ctx, "tcp", address)
	if err != nil {
		return nil, E.Cause(err, "log_report_listen")
	}
	server := &http.Server{
		Handler:           hachimi.ReportHandler(logger),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       time.Minute,
	}
	go func() {
		err := server.Serve(listener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("log_report_listen: ", err)
		}
	}()
	return server, nil
}

// reportWriter picks lines from the log of the whole process. That way it also
// sees those of the dialer, of the connection manager and, on Android, of the
// root process. The configured log level does not apply.
type reportWriter struct {
	add   func(at time.Time, line string)
	all   bool
	own   string // where lines go by HTTP: with all, sending would make more of them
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
	if strings.Contains(message, clientMark) || w.own != "" && strings.Contains(message, w.own) {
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
