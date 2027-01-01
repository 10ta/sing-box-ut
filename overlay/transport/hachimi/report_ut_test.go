package hachimi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	"github.com/sagernet/sing-box/transport/hachimi/internal/protocol"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// newTestReporter waits 0.1 s where others wait a second.
func newTestReporter() *Reporter {
	r := NewReporter("phone")
	r.second = 100 * time.Millisecond
	return r
}

func startReportService(t *testing.T, ctx context.Context, mode testObfsMode, logs *testLogger, take bool, masquerade http.Handler) M.Socksaddr {
	return startServiceWith(t, ctx, nil, "127.0.0.1:0", ServiceOptions{
		Logger: logs, Trace: true, MeowPassword: mode.meow, MeowFEC: mode.fec, Handler: echoHandler{},
		Congestion: congestion.Options{Limiter: congestion.NewRateLimiter(12_500_000)},
		TakeLogs:   take, MasqueradeHandler: masquerade,
	})
}

// awaitSent returns when the server has confirmed every line.
func (r *Reporter) awaitSent(t *testing.T) {
	t.Helper()
	for range 200 {
		if !r.pending() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("lines are left")
}

const reported = `client: phone/[0-9a-f]{4} #(\d+) \d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}\S+ `

// Lines from before, during and between the connections of a client all arrive,
// once and in order, and the server says which connections belong together.
func TestReport(t *testing.T) {
	for _, mode := range append(testObfs, fecMode) {
		for _, split := range []bool{false, true} {
			name := mode.name
			if split {
				name += "/split"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				serverLogs, clientLogs := newTestLogger(t), newTestLogger(t)
				server := startReportService(t, ctx, mode, serverLogs, true, nil)
				reporter := newTestReporter()
				options := tracedOptions(t, ctx, mode, server, clientLogs)
				options.Report = reporter
				if split {
					options.Download = &DownloadOptions{Dialer: N.SystemDialer, ServerAddress: server}
				}
				client := startClient(t, options)

				reporter.Add(time.Now(), "before a connection")
				if err := smallEcho(ctx, client); err != nil {
					t.Fatal(err)
				}
				serverLogs.await(t, reported+"before a connection$", 1)
				reporter.Add(time.Now(), "with \x1b one\n 🇭🇰")
				serverLogs.await(t, reported+`with \? one  🇭🇰$`, 1)
				reporter.awaitSent(t)

				client.CloseWithError(errors.New("cut"))
				for i := range 600 { // more than a request takes
					reporter.Add(time.Now(), "between "+strconv.Itoa(i))
				}
				// a restart: another client, the same lines
				client = startClient(t, options)
				if err := smallEcho(ctx, client); err != nil {
					t.Fatal(err)
				}
				reporter.awaitSent(t)
				if serverLogs.matching(reported+"between 599$") == nil {
					t.Fatal("the last line is missing")
				}
				for i, line := range serverLogs.matching(reported) {
					if line[1] != strconv.Itoa(i+1) {
						t.Fatalf("line %d is %q", i+1, line[0])
					}
				}

				role := "both"
				if split {
					role = "up"
				}
				connected := serverLogs.await(t, `client: phone/[0-9a-f]{4} connected, there (c=[0-9a-f]{8} role=`+role+`), here (c=[0-9a-f]{8} role=`+role+`); its clock is \d+\.\ds (?:behind|ahead)$`, 2)
				if len(connected) != 2 {
					t.Fatalf("%d connections offered their log", len(connected))
				}
				for _, names := range connected {
					if clientLogs.matching("event: open "+names[1]) == nil || serverLogs.matching("event: open "+names[2]) == nil {
						t.Fatalf("unknown: %q", names[0])
					}
				}
			})
		}
	}
}

// detourFor has lines of reporter go to an HTTP server of their own.
func detourFor(t *testing.T, ctx context.Context, reporter *Reporter) *testLogger {
	t.Helper()
	logs := newTestLogger(t)
	server := httptest.NewServer(ReportHandler(logs))
	t.Cleanup(server.Close)
	go reporter.ServeDetour(ctx, newTestLogger(t), http.DefaultTransport, server.URL)
	return logs
}

const detoured = `client: phone/[0-9a-f]{4} over http #(\d+) \d{4}-\d\d-\d\dT\S+ `

// While the server cannot be reached, the lines go the other way, once and in
// order.
func TestReportDetour(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reporter := newTestReporter()
	logs := detourFor(t, ctx, reporter)
	options := tracedOptions(t, ctx, fecMode, silentServer(t), nil)
	options.Report = reporter
	client := startClient(t, options)
	const lines = 600 // more than a request takes
	for i := range lines {
		reporter.Add(time.Now(), "no way out "+strconv.Itoa(i))
	}
	time.Sleep((reportStranded + 5) * reporter.second)
	if logs.matching("no way out") != nil {
		t.Fatal("sent before anything had failed")
	}
	if err := smallEcho(ctx, client); err == nil {
		t.Fatal("connected to nobody")
	}
	reporter.awaitSent(t)
	found := logs.matching(detoured + `no way out \d+$`)
	if len(found) != lines {
		t.Fatalf("%d of %d lines", len(found), lines)
	}
	for i, line := range found {
		if line[1] != strconv.Itoa(i+1) {
			t.Fatalf("line %d is %q", i+1, line[0])
		}
	}
}

// With a connection that works, or one that has ended in order, nothing goes
// the other way.
func TestReportDetourUnused(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverLogs, reporter := newTestLogger(t), newTestReporter()
	logs := detourFor(t, ctx, reporter)
	reporter.works(false)
	options := tracedOptions(t, ctx, fecMode, startReportService(t, ctx, fecMode, serverLogs, true, nil), nil)
	options.Report = reporter
	client := startClient(t, options)
	if err := smallEcho(ctx, client); err != nil {
		t.Fatal(err)
	}
	reporter.Add(time.Now(), "its own way")
	serverLogs.await(t, reported+"its own way$", 1)
	client.CloseIdleConnections()
	reporter.Add(time.Now(), "after the end")
	time.Sleep((reportStranded + 5) * reporter.second)
	if logs.matching("client: ") != nil || !reporter.pending() {
		t.Fatal("went the other way")
	}
	reporter.works(false)
	logs.await(t, detoured+"after the end$", 1)
}

// A connection that goes silent counts as one that does not work.
func TestReportSilence(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := newSleeper(t, ctx, testObfs[0], startService(t, ctx, testObfs[0]), false)
	client.report = newTestReporter()
	stream := client.open(t, ctx)
	if client.report.down.Load() {
		t.Fatal("down with a connection")
	}
	client.sleep(time.Hour)
	checkEnds(t, stream, 10*time.Second)
	for range 100 { // the stream may end first
		if client.report.down.Load() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the silence went unnoticed")
}

func TestReportHandler(t *testing.T) {
	logs := newTestLogger(t)
	handler := ReportHandler(logs)
	for _, test := range []struct {
		method, offer string
		code          int
	}{
		{http.MethodPost, "phone 3f2a 1767225600000", protocol.StatusLogOK},
		{http.MethodGet, "phone 3f2a 1767225600000", http.StatusNotFound},
		{http.MethodPost, "", http.StatusNotFound},
		{http.MethodPost, "a/b 3f2a 1767225600000", http.StatusNotFound},
		{http.MethodPost, "phone 3f2a now", http.StatusNotFound},
	} {
		request := httptest.NewRequest(test.method, "/", strings.NewReader("#1 line\n"))
		if test.offer != "" {
			request.Header.Set(protocol.HeaderLog, test.offer)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != test.code {
			t.Errorf("%s %q: %d", test.method, test.offer, response.Code)
		}
	}
	if len(logs.matching("")) != 1 || len(logs.matching(`client: phone/3f2a over http #1 line$`)) != 1 {
		t.Fatalf("%q", logs.matching(".*"))
	}
}

// A server that does not say it takes the log gets none of it, and neither
// does the site it masquerades as. The lines wait for a better one.
func TestReportNotTaken(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var masqueraded atomic.Int64
	serverLogs := newTestLogger(t)
	refusing := startReportService(t, ctx, testObfsMode{}, serverLogs, false, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		masqueraded.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	for name, server := range map[string]M.Socksaddr{"off": refusing, "hysteria2": startOldService(t, ctx)} {
		t.Run(name, func(t *testing.T) {
			reporter := newTestReporter()
			reporter.Add(time.Now(), "private")
			options := tracedOptions(t, ctx, testObfsMode{}, server, nil)
			options.Report = reporter
			client := startClient(t, options)
			if err := smallEcho(ctx, client); err != nil {
				t.Fatal(err)
			}
			time.Sleep(5 * reportFirst * reporter.second)
			if err := smallEcho(ctx, client); err != nil {
				t.Fatal(err)
			}
			if !reporter.pending() {
				t.Fatal("the lines are gone")
			}
		})
	}
	if masqueraded.Load() != 0 || serverLogs.matching("client: ") != nil {
		t.Fatal("something was sent")
	}
}

// Who has not authenticated, or has not been answered, sees the masquerade.
func TestReportUnasked(t *testing.T) {
	logs := newTestLogger(t)
	session := &serverSession[int]{Service: &Service[int]{logger: logs, takeLogs: true, masqueradeHandler: http.NotFoundHandler()}}
	request := httptest.NewRequest(http.MethodPost, "https://"+protocol.URLHost+protocol.URLPathLog, strings.NewReader("#1 forged\n"))
	response := httptest.NewRecorder()
	session.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound || logs.matching("forged") != nil {
		t.Fatal("answered ", response.Code)
	}
}

// What a client can do to the server's log has limits.
func TestReportLimits(t *testing.T) {
	logs := newTestLogger(t)
	pace := new(reportPace)
	log := &clientLog{logger: logs, pace: pace, client: "phone/0000"}
	post := func(body string) int {
		response := httptest.NewRecorder()
		log.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "https://"+protocol.URLHost+protocol.URLPathLog, strings.NewReader(body)))
		return response.Code
	}
	if code := post("one\n\ntwo\r\x1b[31m\xff\n"); code != protocol.StatusLogOK {
		t.Fatal(code)
	}
	if len(logs.matching(`client: phone/0000 one$`)) != 1 || len(logs.matching(`client: phone/0000 two\?\?\[31m\?$`)) != 1 || len(logs.matching("")) != 2 {
		t.Fatalf("%q", logs.matching(".*"))
	}
	if code := post(strings.Repeat("x", reportMaxBody+1)); code != http.StatusBadRequest {
		t.Fatal(code)
	}
	if code := post(strings.Repeat("long", reportMaxLine)); code != protocol.StatusLogOK {
		t.Fatal(code)
	}
	if found := logs.matching("(?:long)+"); len(found) != 1 || len(found[0][0]) != reportMaxLine {
		t.Fatal("a line of any length")
	}
	pace.free = time.Now().Add(2 * reportPatience)
	if code := post("three\n"); code != http.StatusTooManyRequests {
		t.Fatal(code)
	}

	pace, start := new(reportPace), time.Now()
	for i := range 3 {
		if wait, ok := pace.reserve(start, reportRate); !ok || wait != time.Duration(i)*time.Second {
			t.Fatal(i, wait, ok)
		}
	}
	if wait, ok := pace.reserve(start.Add(time.Minute), 1); !ok || wait != 0 {
		t.Fatal(wait, ok)
	}
}

// The buffer keeps the latest lines, and the numbers show what is missing.
func TestReporterBuffer(t *testing.T) {
	reporter := NewReporter("phone")
	const lines = 3 * reportBuffer / 1000
	for i := range lines {
		reporter.Add(time.Now(), fmt.Sprintf("%0999d", i))
	}
	if reporter.size > reportBuffer || reporter.size < reportBuffer-2000 {
		t.Fatal(reporter.size)
	}
	sum := 0
	for _, line := range reporter.lines {
		sum += len(line.text) + 1
	}
	if sum != reporter.size {
		t.Fatalf("%d bytes counted as %d", sum, reporter.size)
	}
	body, last := reporter.batch()
	if len(body) > reportBatch || len(body) < reportBatch/2 || strings.Count(body, "\n") != int(last-reporter.lines[0].number)+1 {
		t.Fatal(len(body), last)
	}
	if !reporter.sent(last) || reporter.lines[0].number != last+1 {
		t.Fatal("not the next one")
	}
	if reporter.sent(lines) || reporter.size != 0 {
		t.Fatal("not empty: ", reporter.size)
	}
	if body, last = reporter.batch(); body != "" || last != 0 {
		t.Fatal(body, last)
	}
}

func TestReportName(t *testing.T) {
	for name, good := range map[string]bool{"phone": true, "Pixel_9-pro.1": true, "": false, "a b": false, "a/b": false, "é": false, strings.Repeat("x", reportMaxName+1): false} {
		if err := CheckReportName(name); (err == nil) != good {
			t.Error(name, ": ", err)
		}
	}
}
