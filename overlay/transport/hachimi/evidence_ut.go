package hachimi

// Evidence: what happened to the connections, as records with fixed fields in
// one file on the server, for scripts/hachimi-evidence.py to read.
// Both ends record what they see themselves. The client sends its records the
// way log_report sends lines: the same queue, connection, confirmation and
// limits, but no text of the log. The server puts them next to its own and
// says itself who they are from.
//
//	{"i":7,"t_us":5120,"source":"server_local","epoch":"…","rec":{"seq":5,"t_us":5119,"kind":"open","c":"1a2b3c4d","leg":"up",…}}
//	{"i":8,"t_us":9001,"source":"client_authenticated","epoch":"…","scope":"u1","client":"…","via":"1a2b3c4d","rec":{…}}
//
// A record has no place for an address, a destination, a name or the text of
// an error: numbers under known names, and words of a fixed list. What is not
// measured is left out; it is not 0. Times are microseconds of the clock of
// the process that recorded them, since it began.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/transport/hachimi/internal/protocol"
	E "github.com/sagernet/sing/common/exceptions"
)

const (
	// evidenceOffer ends the header that offers records instead of a log, and
	// is the answer of a server that takes them. One that takes only a log
	// gives its usual answer, and gets nothing.
	evidenceOffer = "evidence/1"

	evidenceMaxLine = 1 << 10
	evidenceMaxFile = 32 << 20 // then it becomes file.1, and the one before goes

	evidenceSumEvery = 5 * time.Second
	evidenceQuiet    = 2 * time.Second // without a stream or UDP session: a phase has ended

	// Records of single streams: a burst, then so many a second. The last of
	// the burst are for streams that did not end well.
	evidenceStreams    = 40
	evidenceStreamRate = 4
	evidenceReserve    = 10
)

// evidenceRecord is one observation. Seq counts those of one epoch; the head
// of a batch has none.
type evidenceRecord struct {
	Seq  uint64            `json:"seq,omitempty"`
	At   int64             `json:"t_us"`
	Kind string            `json:"kind"`
	Conn string            `json:"c,omitempty"`
	Leg  string            `json:"leg,omitempty"`
	N    map[string]int64  `json:"n,omitempty"`
	S    map[string]string `json:"s,omitempty"`
}

// evidenceSink is where an end puts its records: the client's Reporter, or the
// server's file.
type evidenceSink interface {
	evidence(record evidenceRecord)
	// streamRecord says whether there is room for the record of a stream.
	streamRecord(important bool) bool
}

// Every counter of a connection, as totals since it opened. Those of FEC are
// the path's: they start again with path_epoch.
var evidenceTotals = []string{
	"app_tx", "app_rx", "streams", "streams_omitted", "udp_sessions",
	"quic_tx", "quic_rx", "pkts_tx", "pkts_rx", "pkts_lost", "rtt_us", "rtt_min_us",
	"path_epoch", "fec_tx_source", "fec_tx_repair", "fec_tx_plain", "fec_tx_tally",
	"fec_rx_source", "fec_rx_repair", "fec_rx_plain", "fec_rx_tally", "fec_rebuilt", "write_errors",
}

// evidenceKinds are the records there are, each with the names of its numbers.
var evidenceKinds = map[string][]string{
	"start":  {"cpus"},
	"config": {"fec", "path_selection", "candidates", "handshake_ports", "stream_startup", "chrome"},
	"open":   {"outer_us", "quic_us", "auth_us", "port", "ports"},
	"fail":   {"after_us", "rx_bytes", "port", "ports"},
	"pair":   nil,
	"path":   append([]string{"rtt_from_us", "rtt_to_us"}, evidenceTotals...),
	"stream": {"ref", "up_bytes", "down_bytes", "reply_us", "dial_us", "first_us", "last_us", "gap_us", "open_us"},
	"sum":    evidenceTotals,
	"seal":   {"streams", "udp_sessions"},
	"close":  append([]string{"life_us", "quiet_us"}, evidenceTotals...),
	"batch":  {"last", "acked", "dropped", "queued_bytes", "oldest_us", "retries", "wall_ms"},

	// The server's only.
	"link":     nil,
	"received": {"records", "bytes", "bad", "waited_us"},
}

// evidenceWords are the texts a record may have, each with the words allowed.
var evidenceWords = map[string][]string{
	"carrier": {"udp", "mambo"},
	"stage":   {"dial", "outer", "quic", "auth"},
	"by":      {"local", "peer", "timeout", "network"},
	"reason":  {"idle_timeout", "silent", "handshake_timeout", "deadline", "canceled", "closed", "peer_closed", "crypto", "transport", "stateless_reset", "no_split", "network", "other"},
	// How a download ended. Client: with its end, with a reset, by another
	// error, refused by the server, or not at all before the stream was
	// closed here. Server: closed in order, interrupted, or interrupted where
	// the client can only be shown an end.
	"end": {"eof", "reset", "error", "refused", "open", "complete", "interrupted", "interrupted_as_eof"},
}

var evidencePatterns = map[string]*regexp.Regexp{
	"version": regexp.MustCompile(`^[0-9A-Za-z.+_-]{1,40}$`),
	"os":      regexp.MustCompile(`^[a-z0-9]{1,16}$`),
	"arch":    regexp.MustCompile(`^[a-z0-9]{1,16}$`),
	"there":   regexp.MustCompile(`^[0-9a-f]{8}$`),
}

var (
	evidenceEpoch = regexp.MustCompile(`^[0-9a-f]{16}$`)
	evidenceLabel = evidencePatterns["there"]
)

func newEvidenceEpoch() string {
	var epoch [8]byte
	_, _ = rand.Read(epoch[:])
	return hex.EncodeToString(epoch[:])
}

// check is for what a client sends: nothing but what the lists above have.
func (r *evidenceRecord) check() bool {
	names, known := evidenceKinds[r.Kind]
	if !known || r.Kind == "link" || r.Kind == "received" || (r.Seq == 0) != (r.Kind == "batch") || r.At < 0 {
		return false
	}
	if r.Conn != "" && !evidenceLabel.MatchString(r.Conn) || !slices.Contains([]string{"", "both", "up", "down"}, r.Leg) {
		return false
	}
	for name := range r.N {
		if !slices.Contains(names, name) {
			return false
		}
	}
	for name, word := range r.S {
		if pattern := evidencePatterns[name]; pattern != nil && pattern.MatchString(word) {
			continue
		}
		if !slices.Contains(evidenceWords[name], word) {
			return false
		}
	}
	return true
}

// evidenceReason names an error without its text, which may have addresses.
func evidenceReason(err error) string {
	var (
		idle        *quic.IdleTimeoutError
		handshake   *quic.HandshakeTimeoutError
		application *quic.ApplicationError
		transport   *quic.TransportError
		reset       *quic.StatelessResetError
		network     net.Error
	)
	switch {
	case errors.As(err, &idle):
		return "idle_timeout"
	case errors.Is(err, errSilent):
		return "silent"
	case errors.As(err, &handshake):
		return "handshake_timeout"
	case errors.As(err, &application):
		if application.Remote {
			return "peer_closed"
		}
		return "closed"
	case errors.As(err, &transport):
		if transport.ErrorCode.IsCryptoError() {
			return "crypto"
		}
		return "transport"
	case errors.As(err, &reset):
		return "stateless_reset"
	case errors.Is(err, errNoSplit):
		return "no_split"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, net.ErrClosed), errors.Is(err, os.ErrClosed), errors.Is(err, io.EOF):
		return "closed"
	case errors.As(err, &network):
		return "network"
	default:
		return "other"
	}
}

var errNoSplit = E.New("the server does not support download on a connection of its own")

// streamBucket limits the records of single streams.
type streamBucket struct {
	access sync.Mutex
	left   float64
	at     time.Time
}

func (b *streamBucket) streamRecord(important bool) bool {
	b.access.Lock()
	defer b.access.Unlock()
	now := time.Now()
	if b.at.IsZero() {
		b.left = evidenceStreams
	} else {
		b.left = min(evidenceStreams, b.left+now.Sub(b.at).Seconds()*evidenceStreamRate)
	}
	b.at = now
	if b.left < 1 || !important && b.left < 1+evidenceReserve {
		return false
	}
	b.left--
	return true
}

// ---- client ----

// reporterEvidence is a Reporter's that sends records instead of lines.
type reporterEvidence struct {
	streamBucket
	start time.Time

	// guarded by Reporter.access
	acked, dropped, retries uint64
}

// NewEvidenceReporter makes a Reporter that sends records, and no line of a
// log: Add does nothing. To the server it is a number for this run.
func NewEvidenceReporter(version string) *Reporter {
	r := NewReporter("evidence")
	r.run = newEvidenceEpoch()
	r.records = &reporterEvidence{start: time.Now()}
	r.evidence(evidenceStart(version))
	return r
}

func evidenceStart(version string) evidenceRecord {
	record := evidenceRecord{
		Kind: "start", N: map[string]int64{"cpus": int64(runtime.NumCPU())},
		S: map[string]string{"os": runtime.GOOS, "arch": runtime.GOARCH},
	}
	if evidencePatterns["version"].MatchString(version) {
		record.S["version"] = version
	}
	return record
}

func (r *Reporter) evidence(record evidenceRecord) {
	record.At = time.Since(r.records.start).Microseconds()
	record.Seq = 0
	text, err := json.Marshal(record)
	if err != nil {
		return
	}
	r.access.Lock()
	r.queue(func(number uint64) string {
		return `{"seq":` + strconv.FormatUint(number, 10) + `,` + string(text[1:])
	})
	r.access.Unlock()
	r.signal()
}

// retried counts a batch that nobody has confirmed: it goes out again.
func (r *Reporter) retried() {
	if r.records != nil {
		r.access.Lock()
		r.records.retries++
		r.access.Unlock()
	}
}

func (r *Reporter) streamRecord(important bool) bool { return r.records.streamRecord(important) }

// batchHead says how far the records go: with r.access held. What the last
// batch that came does not count, nobody knows of.
func (r *Reporter) batchHead() string {
	e := r.records
	head := evidenceRecord{
		At: time.Since(e.start).Microseconds(), Kind: "batch",
		N: map[string]int64{
			"last": int64(r.number), "acked": int64(e.acked), "dropped": int64(e.dropped), "retries": int64(e.retries),
			"queued_bytes": int64(r.size), "oldest_us": time.Since(r.lines[0].added).Microseconds(),
			"wall_ms": time.Now().UnixMilli(),
		},
	}
	text, _ := json.Marshal(head)
	return string(text) + "\n"
}

// takes says whether the server's answer is that it takes what r has.
func (r *Reporter) takes(answer string) bool {
	if r.records != nil {
		return answer == evidenceOffer
	}
	return answer != ""
}

// ---- server ----

// Evidence is the file of a server. The services of one process that write to
// the same file share it: the halves of a pair come in through two.
type Evidence struct {
	streamBucket
	path    string
	version string
	epoch   string
	start   time.Time

	access  sync.Mutex
	file    *os.File
	size    int64
	checked time.Time
	lines   uint64
	number  uint64 // of the server's own records
	lost    uint64 // writes that failed
	scopes  map[string]string
}

// evidenceLine is what the server says of a record.
type evidenceLine struct {
	Line   uint64         `json:"i"`
	At     int64          `json:"t_us"`
	Source string         `json:"source"`
	Epoch  string         `json:"epoch"`
	Scope  string         `json:"scope,omitempty"`  // who has authenticated: u1, u2, … of this epoch
	Client string         `json:"client,omitempty"` // the client's epoch
	Via    string         `json:"via,omitempty"`    // the server's name for the connection that brought it, which need not be the one it is about
	Record evidenceRecord `json:"rec"`
}

const (
	sourceServer = "server_local"
	sourceClient = "client_authenticated"
)

// NewEvidence opens nothing yet.
func NewEvidence(path, version string) *Evidence {
	return &Evidence{path: path, version: version, epoch: newEvidenceEpoch(), start: time.Now(), scopes: make(map[string]string)}
}

// Open makes sure that the file can be written.
func (e *Evidence) Open() error {
	e.access.Lock()
	defer e.access.Unlock()
	if e.file != nil {
		return nil
	}
	if err := e.open(); err != nil {
		return err
	}
	return e.own(evidenceStart(e.version), "", "")
}

func (e *Evidence) open() error {
	file, err := os.OpenFile(e.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return err
	}
	if e.file != nil {
		e.file.Close()
	}
	e.file, e.size, e.checked = file, info.Size(), time.Now()
	return nil
}

// write appends a line, with e.access held. Like a log it waits for the page
// cache, not for the disk.
func (e *Evidence) write(line evidenceLine) error {
	if e.file == nil {
		return os.ErrClosed
	}
	// Who cleans up may remove the file, or empty it.
	if now := time.Now(); now.Sub(e.checked) >= 5*time.Second {
		e.checked = now
		there, err := os.Stat(e.path)
		if here, hereErr := e.file.Stat(); err != nil || hereErr != nil || !os.SameFile(here, there) {
			if err = e.open(); err != nil {
				e.lost++
				return err
			}
		} else {
			e.size = there.Size()
		}
	}
	if e.size >= evidenceMaxFile {
		_ = os.Rename(e.path, e.path+".1")
		if err := e.open(); err != nil {
			e.lost++
			return err
		}
	}
	e.lines++
	line.Line, line.At, line.Epoch = e.lines, time.Since(e.start).Microseconds(), e.epoch
	text, err := json.Marshal(line)
	if err == nil {
		var n int
		n, err = e.file.Write(append(text, '\n'))
		e.size += int64(n)
	}
	if err != nil {
		e.lost++
	}
	return err
}

// own writes a record of the server's, with e.access held; scope and client
// are who it is about, if anyone.
func (e *Evidence) own(record evidenceRecord, scope, client string) error {
	e.number++
	record.Seq, record.At = e.number, time.Since(e.start).Microseconds()
	return e.write(evidenceLine{Source: sourceServer, Scope: scope, Client: client, Record: record})
}

func (e *Evidence) evidence(record evidenceRecord) {
	e.access.Lock()
	defer e.access.Unlock()
	_ = e.own(record, "", "")
}

// sink is nil without a file: an interface with a nil inside is not nil.
func (e *Evidence) sink() evidenceSink {
	if e == nil {
		return nil
	}
	return e
}

// scope names who has authenticated, for this epoch. There are as many as the
// server has passwords.
func (e *Evidence) scope(password string) string {
	e.access.Lock()
	defer e.access.Unlock()
	scope := e.scopes[password]
	if scope == "" {
		scope = "u" + strconv.Itoa(len(e.scopes)+1)
		e.scopes[password] = scope
	}
	return scope
}

// evidenceOf is a connection whose client sends records.
type evidenceOf struct {
	file          *Evidence
	scope, client string
	via           string
}

// take writes what body has. A record that is not as expected is counted, not
// kept: it may say anything.
func (o *evidenceOf) take(body string, waited time.Duration) error {
	records, bad := 0, 0
	o.file.access.Lock()
	defer o.file.access.Unlock()
	for text := range strings.SplitSeq(body, "\n") {
		if text == "" {
			continue
		}
		var record evidenceRecord
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.DisallowUnknownFields()
		if len(text) > evidenceMaxLine || decoder.Decode(&record) != nil || decoder.More() || !record.check() {
			bad++
			continue
		}
		if err := o.file.write(evidenceLine{Source: sourceClient, Scope: o.scope, Client: o.client, Via: o.via, Record: record}); err != nil {
			return err
		}
		if record.Seq != 0 {
			records++
		}
	}
	return o.file.own(evidenceRecord{
		Kind: "received",
		N:    map[string]int64{"records": int64(records), "bytes": int64(len(body)), "bad": int64(bad), "waited_us": waited.Microseconds()},
	}, o.scope, o.client)
}

// acceptEvidence answers a client that offers records: offer is its header
// without the mark. The client's name for the connection and the server's
// belong together from here on.
func (s *serverSession[U]) acceptEvidence(offer, password string, response http.Header) {
	client, _, there, ok := parseOffer(offer)
	_, epoch, _ := strings.Cut(client, "/")
	if s.evidence == nil || s.watch == nil || !ok || !evidenceEpoch.MatchString(epoch) {
		return
	}
	label := labelOf(there)
	if label.c == "" {
		return
	}
	response.Set(protocol.HeaderLog, evidenceOffer)
	scope := s.evidence.scope(password)
	s.evidence.access.Lock()
	_ = s.evidence.own(evidenceRecord{
		Kind: "link", Conn: s.watch.evidence.c, Leg: s.watch.evidence.leg, S: map[string]string{"there": label.c},
	}, scope, epoch)
	s.evidence.access.Unlock()
	s.clientLog.Store(&clientLog{logger: s.logger, pace: &s.reportPace, evidence: &evidenceOf{s.evidence, scope, epoch, s.watch.evidence.c}})
}

// ---- both ends ----

type connLabel struct{ c, leg string }

// labelOf reads what traceLabel writes.
func labelOf(label string) (result connLabel) {
	for _, field := range strings.Fields(label) {
		if c, ok := strings.CutPrefix(field, "c="); ok && evidenceLabel.MatchString(c) {
			result.c = c
		}
		if leg, ok := strings.CutPrefix(field, "role="); ok {
			result.leg = leg
		}
	}
	return result
}

// connEvidence is a connection's; nil without evidence.
type connEvidence struct {
	connLabel
	sink evidenceSink

	tx, rx, streams, omitted, udpSessions atomic.Uint64
	pathEpoch                             atomic.Int64

	access  sync.Mutex
	summed  time.Time
	before  [4]uint64
	packets uint64 // received, when last looked
	heard   time.Time
}

func newConnEvidence(sink evidenceSink, label string) *connEvidence {
	if sink == nil {
		return nil
	}
	now := time.Now()
	return &connEvidence{connLabel: labelOf(label), sink: sink, summed: now, heard: now}
}

func (e *connEvidence) record(kind string, n map[string]int64, s map[string]string) {
	e.sink.evidence(evidenceRecord{Kind: kind, Conn: e.c, Leg: e.leg, N: n, S: s})
}

// evidenceTotals are the connection's counters up to now.
func (w *connWatch) evidenceTotals(n map[string]int64) map[string]int64 {
	e, stats := w.evidence, w.quicConn.ConnectionStats()
	for name, value := range map[string]uint64{
		"app_tx": e.tx.Load(), "app_rx": e.rx.Load(), "streams": e.streams.Load(), "streams_omitted": e.omitted.Load(), "udp_sessions": e.udpSessions.Load(),
		"quic_tx": stats.BytesSent, "quic_rx": stats.BytesReceived, "pkts_tx": stats.PacketsSent, "pkts_rx": stats.PacketsReceived, "pkts_lost": stats.PacketsLost,
	} {
		n[name] = int64(value)
	}
	if rttMeasured(stats) { // before, quic-go says 100 ms
		n["rtt_us"], n["rtt_min_us"] = stats.SmoothedRTT.Microseconds(), stats.MinRTT.Microseconds()
	}
	n["path_epoch"] = e.pathEpoch.Load()
	var path *FECStats
	if w.stats != nil {
		path = w.stats()
	} else if marker := w.fecPath.Load(); marker != nil {
		path = marker.stats
	}
	if path != nil {
		tx, rx := path.tx.sample(), path.rx.sample()
		for name, value := range map[string]uint64{
			"fec_tx_source": tx.source, "fec_tx_repair": tx.repair, "fec_tx_plain": tx.plain, "fec_tx_tally": tx.tally,
			"fec_rx_source": rx.source, "fec_rx_repair": rx.repair, "fec_rx_plain": rx.plain, "fec_rx_tally": rx.tally,
			"fec_rebuilt": path.Rebuilt.Load(), "write_errors": path.writeErrors.Load(),
		} {
			n[name] = int64(value)
		}
	}
	return n
}

// evidenceSum records the totals every while if business has moved them, and at
// the end of a phase. The reports themselves do not move them: they would go on
// for ever.
func (w *connWatch) evidenceSum(now time.Time, end bool) {
	e := w.evidence
	if e == nil {
		return
	}
	e.access.Lock()
	defer e.access.Unlock()
	if packets := w.quicConn.ConnectionStats().PacketsReceived; packets != e.packets {
		e.packets, e.heard = packets, now
	}
	current := [4]uint64{e.tx.Load(), e.rx.Load(), e.streams.Load(), e.udpSessions.Load()}
	if !end && (now.Sub(e.summed) < evidenceSumEvery || current == e.before) {
		return
	}
	e.summed, e.before = now, current
	e.record("sum", w.evidenceTotals(map[string]int64{}), nil)
}

func (w *connWatch) evidenceClose(by string, reason error, life time.Duration) {
	if e := w.evidence; e != nil {
		// For how long nothing had arrived, to half a second: of two legs it
		// tells which one went first.
		e.access.Lock()
		quiet := time.Since(e.heard)
		e.access.Unlock()
		e.record("close", w.evidenceTotals(map[string]int64{"life_us": life.Microseconds(), "quiet_us": quiet.Microseconds()}), map[string]string{"by": by, "reason": evidenceReason(reason)})
	}
}

// evidencePath is called before the trace goes on to the new path: the totals
// are the last of the old one.
func (w *connWatch) evidencePath(from, to time.Duration) {
	if w == nil || w.evidence == nil {
		return
	}
	n := w.evidenceTotals(map[string]int64{"rtt_from_us": from.Microseconds(), "rtt_to_us": to.Microseconds()})
	w.evidence.pathEpoch.Add(1)
	w.evidence.record("path", n, nil)
}

func (w *connWatch) evidenceUDP() {
	if w != nil && w.evidence != nil {
		w.evidence.udpSessions.Add(1)
	}
}

// quieted is called when the connection has lost a stream or a UDP session.
// Once there has been none for a while, the phase gets its end: the totals of
// both directions, while there is a connection to send them on.
func (c *clientQUICConnection) quieted() {
	if c.watch == nil || c.watch.evidence == nil || c.streams != 0 || len(c.udpConnMap) != 0 {
		return
	}
	opened := c.opened
	time.AfterFunc(evidenceQuiet, func() {
		c.access.Lock()
		quiet := c.opened == opened && c.streams == 0 && len(c.udpConnMap) == 0
		select {
		case <-c.connDone:
			quiet = false
		default:
		}
		c.access.Unlock()
		if !quiet {
			return
		}
		legs := []*connWatch{c.watch}
		if c.download != nil {
			legs = append(legs, c.download.watch)
		}
		for _, leg := range legs {
			leg.evidenceSum(time.Now(), true)
		}
		e := c.watch.evidence
		e.sink.evidence(evidenceRecord{Kind: "seal", Conn: e.c, Leg: "both", N: map[string]int64{
			"streams": int64(e.streams.Load()), "udp_sessions": int64(e.udpSessions.Load()),
		}})
	})
}

// streamEvidence follows one TCP connection; nil without evidence. Its bytes
// are those of the application: on the way out what QUIC has taken, which the
// other end need not have.
type streamEvidence struct {
	upload, download *connWatch // the same without a split
	ref              uint64     // the stream's ID on the upload connection
	start            time.Time
	server           bool

	up, down atomic.Uint64

	access                   sync.Mutex
	reply, first, last, idle time.Duration // from start; idle: the longest between two reads of the download
	end                      string
	done                     bool
}

func newStreamEvidence(upload, download *connWatch, ref quic.StreamID, server bool) *streamEvidence {
	if upload == nil || upload.evidence == nil || download == nil || download.evidence == nil {
		return nil
	}
	return &streamEvidence{upload: upload, download: download, ref: uint64(ref), server: server, start: time.Now()}
}

// moveUp and moveDown take what one call has moved, at either end.
func (s *streamEvidence) moveUp(n int) {
	if s == nil || n <= 0 {
		return
	}
	s.up.Add(uint64(n))
	if s.server {
		s.upload.evidence.rx.Add(uint64(n))
	} else {
		s.upload.evidence.tx.Add(uint64(n))
	}
}

func (s *streamEvidence) moveDown(n int) {
	if s == nil || n <= 0 {
		return
	}
	s.down.Add(uint64(n))
	if s.server {
		s.download.evidence.tx.Add(uint64(n))
	} else {
		s.download.evidence.rx.Add(uint64(n))
	}
	at := max(time.Since(s.start), 1)
	s.access.Lock()
	if s.first == 0 {
		s.first = at
	} else {
		s.idle = max(s.idle, at-s.last)
	}
	s.last = at
	s.access.Unlock()
}

// replied is when the server has connected the target, or said so.
func (s *streamEvidence) replied() {
	if s == nil {
		return
	}
	at := max(time.Since(s.start), 1)
	s.access.Lock()
	if s.reply == 0 {
		s.reply = at
	}
	s.access.Unlock()
}

// ended notes how the download ended; the first reason counts.
func (s *streamEvidence) ended(how string) {
	if s == nil {
		return
	}
	s.access.Lock()
	if s.end == "" {
		s.end = how
	}
	s.access.Unlock()
}

func (s *streamEvidence) readError(err error) {
	if s == nil || err == nil {
		return
	}
	var stream *quic.StreamError
	switch {
	case errors.Is(err, io.EOF):
		s.ended("eof")
	case errors.Is(err, os.ErrDeadlineExceeded):
		// The application may go on.
	case errors.As(err, &stream) && stream.Remote:
		s.ended("reset")
	case errors.As(err, &stream):
		s.ended("open") // closed here
	default:
		s.ended("error")
	}
}

// close records the stream, once.
func (s *streamEvidence) close() {
	if s == nil {
		return
	}
	s.access.Lock()
	defer s.access.Unlock()
	if s.done {
		return
	}
	s.done = true
	if s.end == "" {
		switch {
		case !s.server:
			s.end = "open"
		case s.download.quicConn.Context().Err() != nil:
			s.end = "error"
		default:
			s.end = "complete"
		}
	}
	e := s.upload.evidence
	e.streams.Add(1)
	if s.upload != s.download {
		s.download.evidence.streams.Add(1)
	}
	if !e.sink.streamRecord(s.end != "eof" && s.end != "complete") {
		e.omitted.Add(1)
		return
	}
	n := map[string]int64{"ref": int64(s.ref), "up_bytes": int64(s.up.Load()), "down_bytes": int64(s.down.Load()), "open_us": time.Since(s.start).Microseconds()}
	reply := "reply_us"
	if s.server {
		reply = "dial_us"
	}
	for name, at := range map[string]time.Duration{reply: s.reply, "first_us": s.first, "last_us": s.last} {
		if at != 0 {
			n[name] = at.Microseconds()
		}
	}
	if s.last > s.first {
		n["gap_us"] = s.idle.Microseconds()
	}
	e.sink.evidence(evidenceRecord{Kind: "stream", Conn: e.c, Leg: "both", N: n, S: map[string]string{"end": s.end}})
}

// evidenceConfig records what a client goes by for one connection, with the
// defaults filled in.
func (c *Client) evidenceConfig(leg string, options *ClientOptions) {
	if c.evidence == nil {
		return
	}
	record := evidenceRecord{Kind: "config", Leg: leg, N: map[string]int64{
		"fec": yes(c.meowFEC), "path_selection": yes(c.pathSelection.Enabled), "handshake_ports": int64(max(c.handshakePorts, 1)),
		"stream_startup": yes(c.congestion.StreamStartup), "chrome": yes(options.ChromeParrot),
	}}
	if c.pathSelection.Enabled {
		record.N["candidates"] = int64(c.pathSelection.Candidates)
	}
	if options.Carrier != "" {
		record.S = map[string]string{"carrier": options.Carrier}
	}
	c.evidence.evidence(record)
}

func yes(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
