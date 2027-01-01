package hachimi

// A client's log, kept by its server: a phone holds a few minutes of it, and
// by the time somebody looks, what matters is gone.
//
//   - The client collects lines in memory, never on the disk, and sends them on
//     the connection there is. It opens none for them: what happens without a
//     connection waits for the next one, and the oldest lines go first when
//     there are too many.
//   - Each line has a number and the client's time. A gap in the numbers is
//     lines lost; one that comes twice is one whose receipt got lost.
//   - Reporters of a group help each other: lines that have waited for long go
//     over the connection of another outbound, to its server, marked with the
//     run they belong to. Otherwise nobody hears of a node that does not work
//     until it works again.
//   - A server that has not said it takes them gets none. It would pass the
//     request on to the site it masquerades as.
//   - The server takes them only from who has authenticated, up to reportRate,
//     as printable text, and logs each at info:
//
//	client: phone/3f2a connected, there c=… role=…, here c=… role=…; its clock is 2.9s behind
//	client: phone/3f2a #17 2026-01-31T06:59:47.123+08:00 INFO[0042] outbound/hachimi[out]: event: open c=…
//	client: phone/77b0 for 3f2a #18 2026-01-31T07:00:12.456+08:00 INFO[0067] outbound/hachimi[out]: event: fail c=…

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sagernet/quic-go/http3"
	"github.com/sagernet/sing-box/transport/hachimi/internal/protocol"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
)

const (
	reportBuffer  = 1 << 20  // of lines that wait
	reportBatch   = 16 << 10 // one request, unless a single line is longer
	reportMaxBody = 64 << 10 // the server's limit for one
	reportMaxLine = 4 << 10
	reportMaxName = 32

	reportRate     = 32 << 10 // bytes per second the server takes from all clients
	reportPatience = 5 * time.Second
	reportTimeout  = 15 * time.Second // of a request; longer than that patience

	reportTime = "2006-01-02T15:04:05.000Z07:00"
)

// The client's waits, in seconds (Reporter.second).
const (
	reportFirst = 1  // after a connection has opened: the requests go first
	reportDelay = 5  // after a line: more will follow
	reportNext  = 1  // between two requests with more to come
	reportRetry = 30 // after a failure

	reportLook     = 5  // between two looks at the rest of the group
	reportStranded = 15 // a line that has waited this long goes another way
)

// ---- client ----

// Reporter holds the lines of one client until its server has them. It may
// outlast the client: a restart is what people try when nothing works.
type Reporter struct {
	name   string
	run    string // the numbers start again with the program
	second time.Duration
	wake   chan struct{}

	sending sync.Mutex // one request at a time

	group atomic.Pointer[ReportGroup] // nil: its lines go to its own server only

	access sync.Mutex
	lines  []reportLine
	size   int
	number uint64 // of the last line
}

type reportLine struct {
	number uint64
	at     time.Time // when it was added
	text   string
}

// ReportGroup is the reporters of one device that may use each other's
// connections.
type ReportGroup struct {
	access  sync.Mutex
	members []*Reporter
}

// SetGroup has r join group, or leave the one it is in if group is nil.
func (r *Reporter) SetGroup(group *ReportGroup) {
	old := r.group.Swap(group)
	if old == group {
		return
	}
	if old != nil {
		old.access.Lock()
		old.members = slices.DeleteFunc(old.members, func(it *Reporter) bool { return it == r })
		old.access.Unlock()
	}
	if group != nil {
		group.access.Lock()
		group.members = append(group.members, r)
		group.access.Unlock()
	}
}

func (r *Reporter) others() []*Reporter {
	group := r.group.Load()
	if group == nil {
		return nil
	}
	group.access.Lock()
	defer group.access.Unlock()
	return slices.DeleteFunc(slices.Clone(group.members), func(it *Reporter) bool { return it == r })
}

// CheckReportName says whether name can stand for a client in a log.
func CheckReportName(name string) error {
	if name == "" || len(name) > reportMaxName || strings.ContainsFunc(name, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.", r))
	}) {
		return E.New("a name of 1 to ", reportMaxName, " letters, digits, '-', '_' and '.' is needed, not ", strconv.Quote(name))
	}
	return nil
}

// NewReporter expects a name that CheckReportName accepts.
func NewReporter(name string) *Reporter {
	var run [2]byte
	_, _ = rand.Read(run[:])
	return &Reporter{name: name, run: hex.EncodeToString(run[:]), second: time.Second, wake: make(chan struct{}, 1)}
}

// Add takes a line. It may be called while a line is being logged: it does not
// wait for the network and logs nothing.
func (r *Reporter) Add(at time.Time, text string) {
	text = printable(text)
	r.access.Lock()
	r.number++
	line := reportLine{r.number, time.Now(), "#" + strconv.FormatUint(r.number, 10) + " " + at.Format(reportTime) + " " + text}
	r.lines = append(r.lines, line)
	r.size += len(line.text) + 1
	for r.size > reportBuffer {
		r.dropFirst()
	}
	r.access.Unlock()
	r.signal()
}

func (r *Reporter) dropFirst() {
	r.size -= len(r.lines[0].text) + 1
	r.lines[0] = reportLine{}
	r.lines = r.lines[1:]
}

func (r *Reporter) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Reporter) pending() bool {
	r.access.Lock()
	defer r.access.Unlock()
	return len(r.lines) > 0
}

func (r *Reporter) stranded() bool {
	r.access.Lock()
	defer r.access.Unlock()
	return len(r.lines) > 0 && time.Since(r.lines[0].at) >= reportStranded*r.second
}

// batch returns the first lines, each after mark, and the number of the last
// of them.
func (r *Reporter) batch(mark string) (body string, last uint64) {
	r.access.Lock()
	defer r.access.Unlock()
	var b strings.Builder
	for _, line := range r.lines {
		if b.Len() > 0 && b.Len()+len(mark)+len(line.text) >= reportBatch {
			break
		}
		b.WriteString(mark)
		b.WriteString(line.text)
		b.WriteByte('\n')
		last = line.number
	}
	return b.String(), last
}

// sent forgets the lines up to last and reports whether there are more.
func (r *Reporter) sent(last uint64) (more bool) {
	r.access.Lock()
	defer r.access.Unlock()
	for len(r.lines) > 0 && r.lines[0].number <= last {
		r.dropFirst()
	}
	return len(r.lines) > 0
}

// offer is the header that asks the server whether it takes the log.
func (r *Reporter) offer(now time.Time, attempt *attempt) string {
	header := r.name + " " + r.run + " " + strconv.FormatInt(now.UnixMilli(), 10)
	if attempt != nil {
		header += " " + attempt.label
	}
	return header
}

// serve sends what there is, and what comes, until conn has ended.
func (r *Reporter) serve(conn *clientQUICConnection) {
	wait := reportFirst
	for {
		for !r.pending() {
			select {
			case <-r.wake:
				wait = reportDelay
			case <-conn.connDone:
				return
			}
		}
		select {
		case <-time.After(time.Duration(wait) * r.second):
		case <-conn.connDone:
			r.signal() // the connection after this one may be waiting
			return
		}
		more, err := r.send(conn)
		switch {
		case err != nil:
			wait = reportRetry
		case more:
			wait = reportNext
		default:
			wait = reportDelay
		}
	}
}

// carry sends over conn what the others of the group cannot send themselves,
// until conn has ended.
func (r *Reporter) carry(conn *clientQUICConnection) {
	ticker := time.NewTicker(reportLook * r.second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
		case <-conn.connDone:
			return
		}
		for _, other := range r.others() {
			for more := true; more && other.stranded(); {
				var err error
				more, err = other.sendFor(conn)
				if err != nil {
					break
				}
				select {
				case <-time.After(reportNext * r.second):
				case <-conn.connDone:
					return
				}
			}
		}
	}
}

func (r *Reporter) send(conn *clientQUICConnection) (more bool, err error) {
	r.sending.Lock()
	defer r.sending.Unlock()
	return r.sendBatch(conn, "")
}

// sendFor sends over the connection of another outbound, unless a request of
// r is under way.
func (r *Reporter) sendFor(conn *clientQUICConnection) (more bool, err error) {
	if !r.sending.TryLock() {
		return false, nil
	}
	defer r.sending.Unlock()
	return r.sendBatch(conn, "for "+r.run+" ")
}

func (r *Reporter) sendBatch(conn *clientQUICConnection, mark string) (more bool, err error) {
	// The server takes one request of a connection at a time.
	conn.reporting.Lock()
	defer conn.reporting.Unlock()
	body, last := r.batch(mark)
	if last == 0 {
		return false, nil
	}
	transport, ok := conn.transport.(*http3.Transport)
	if !ok {
		return false, E.New("no way to send a request")
	}
	ctx, cancel := context.WithTimeout(conn.quicConn.Context(), reportTimeout)
	defer cancel()
	request := serverRequest(protocol.URLPathLog)
	request.Body = io.NopCloser(strings.NewReader(body))
	request.ContentLength = int64(len(body))
	response, err := transport.RoundTripOpt(request.WithContext(ctx), http3.RoundTripOpt{OnlyCachedConn: true})
	if err != nil {
		return false, err
	}
	_ = response.Body.Close()
	if response.StatusCode != protocol.StatusLogOK {
		return false, E.New("status code ", response.StatusCode)
	}
	return r.sent(last), nil
}

// printable makes one line of text that a log can take.
func printable(text string) string {
	if len(text) > reportMaxLine {
		text = text[:reportMaxLine] + "…"
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return ' '
		case r == utf8.RuneError || !unicode.IsPrint(r):
			return '?'
		}
		return r
	}, text)
}

// ---- server ----

// reportPace limits what all clients of a service log together.
type reportPace struct {
	access sync.Mutex
	free   time.Time
}

// reserve returns how long to wait before size bytes are logged, or not ok if
// that is too long.
func (p *reportPace) reserve(now time.Time, size int) (wait time.Duration, ok bool) {
	p.access.Lock()
	defer p.access.Unlock()
	if p.free.Before(now) {
		p.free = now
	}
	wait = p.free.Sub(now)
	if wait > reportPatience {
		return 0, false
	}
	p.free = p.free.Add(time.Duration(size) * time.Second / reportRate)
	return wait, true
}

// clientLog is a connection whose client sends its log.
type clientLog struct {
	logger logger.Logger
	pace   *reportPace
	client string
	access sync.Mutex
}

// acceptLog answers a client that offers its log.
func (s *serverSession[U]) acceptLog(offer string, response http.Header) {
	fields := strings.SplitN(offer, " ", 4)
	if !s.takeLogs || s.logger == nil || len(fields) < 3 || CheckReportName(fields[0]) != nil || CheckReportName(fields[1]) != nil {
		return // no answer in the response: the client sends nothing
	}
	clock, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		return
	}
	response.Set(protocol.HeaderLog, "1")
	there, here := "unnamed", s.quicConn.RemoteAddr().String()
	if len(fields) == 4 {
		there = printable(fields[3])
	}
	if s.watch != nil {
		here = s.watch.label
	}
	client := fields[0] + "/" + fields[1]
	// Half a round trip is part of it.
	behind := time.Since(time.UnixMilli(clock)).Seconds()
	way := "behind"
	if behind < 0 {
		behind, way = -behind, "ahead"
	}
	s.logger.Info("client: ", client, " connected, there ", there, ", here ", here, fmt.Sprintf("; its clock is %.1fs %s", behind, way))
	s.clientLog.Store(&clientLog{logger: s.logger, pace: &s.reportPace, client: client})
}

func (l *clientLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !l.access.TryLock() {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	defer l.access.Unlock()
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, reportMaxBody))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	wait, ok := l.pace.reserve(time.Now(), len(body))
	if !ok {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	select {
	case <-time.After(wait):
	case <-r.Context().Done():
		return
	}
	for _, line := range strings.Split(string(body), "\n") {
		if line != "" {
			l.logger.Info("client: ", l.client, " ", printable(line))
		}
	}
	w.WriteHeader(protocol.StatusLogOK)
}
