package hachimi

// Client stall log, with hachimi_trace. Each TCP stream measures how long it
// waits after its last write: for the server's reply (the server dialled the
// target) and then for data. A wait of streamSlowAfter or more is logged when
// it ends (data arrives, or the stream closes), with what the whole QUIC
// connection did during it (from samples taken every connSampleEvery) and the
// sender's state: a connection that kept receiving meanwhile points at the
// target, one that received nothing (or lost much) at the tunnel.
//
// Separately, the same sampler reports outstanding Write calls. A long
// Write is not necessarily stuck: check connection progress alongside it.
// No per-Write timer, goroutine, or allocation is needed.
//
// Times are taken just before each write: the answer can be read before
// Write returns. Measured from the last write, not the first: an upload that takes long and
// is then answered at once is no wait. A long poll (a request the server holds
// until it has news) does log its wait; its destination and a connection that
// kept receiving tell it apart.

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/quic-go"
	quicCongestion "github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
)

const (
	streamSlowAfter = 3 * time.Second
	connSampleEvery = 500 * time.Millisecond
	connSamples     = 128 // 64 s
)

type connSample struct {
	at    time.Time
	stats quic.ConnectionStats
}

// connWatch samples one QUIC connection's counters for the stall log.
type connWatch struct {
	logger   logger.Logger
	quicConn *quic.Conn
	sender   atomic.Pointer[senderBox]
	fecPath  atomic.Pointer[fecTracePath]
	label    string           // names the connection, see traceLabel
	stats    func() *FECStats // of the current path; nil: fecPath
	reason   atomic.Pointer[error]
	stalled  atomic.Bool

	targetLogged, targetSkipped atomic.Int64

	// Only the sampling loop uses these.
	tracer  tracer
	last    traceCounters
	sampled time.Time

	start   time.Time                   // monotonic origin for pending writes
	written atomic.Uint64               // bytes accepted by completed TCP writes
	streams map[*streamWait]M.Socksaddr // guarded by access
	access  sync.Mutex
	samples [connSamples]connSample

	writes       int // Write calls under way, see writing
	writesAccess sync.Mutex

	next  int
	count int
}

type senderBox struct {
	cc quicCongestion.CongestionControlEx
}

// newConnWatch returns nil without hachimi_trace or a logger; every method
// that callers use unchecked accepts nil. The FEC counters come from path, the
// client's socket (see tracePath), or from stats, the server's.
func newConnWatch(log logger.Logger, quicConn *quic.Conn, sender quicCongestion.CongestionControlEx, trace bool, label string, path any, stats func() *FECStats) *connWatch {
	if !trace || log == nil {
		return nil
	}
	w := &connWatch{logger: log, quicConn: quicConn, start: time.Now(), streams: make(map[*streamWait]M.Socksaddr), label: label, stats: stats}
	w.setSender(sender)
	w.tracePath(path) // before the first sample, which the next is compared with
	w.sample(time.Now())
	go w.run()
	return w
}

func (w *connWatch) run() {
	timer := time.NewTimer(untilSample(time.Now()))
	defer timer.Stop()
	for {
		select {
		case <-w.quicConn.Context().Done():
			now := time.Now()
			w.traceStep(now, w.quicConn.ConnectionStats())
			state, _ := w.state()
			w.traceLines(w.tracer.finish(state))
			w.closed(now)
			return
		case <-timer.C:
			w.sample(time.Now())
			timer.Reset(untilSample(time.Now()))
		}
	}
}

// untilSample aligns the samples of all connections, on both ends, to the
// clock.
func untilSample(now time.Time) time.Duration {
	wait := connSampleEvery - time.Duration(now.UnixNano()%int64(connSampleEvery))
	if wait < connSampleEvery/10 {
		wait += connSampleEvery
	}
	return wait
}

func (w *connWatch) state() (state *congestion.State, sender quicCongestion.CongestionControlEx) {
	box := w.sender.Load()
	if box == nil {
		return nil, nil
	}
	if s, ok := congestion.StateOf(box.cc); ok {
		state = &s
	}
	return state, box.cc
}

func (w *connWatch) traceStep(now time.Time, stats quic.ConnectionStats) {
	var path *FECStats
	if w.stats != nil {
		path = w.stats()
	} else if marker := w.fecPath.Load(); marker != nil {
		path = marker.stats
	}
	state, sender := w.state()
	counters := readTrace(stats, path, sender)
	if !w.sampled.IsZero() && now.After(w.sampled) {
		step := counters.since(&w.last, now, now.Sub(w.sampled))
		w.traceLines(w.tracer.add(step, state, w.stalled.Swap(false)))
	}
	w.last, w.sampled = counters, now
}

func (w *connWatch) traceLines(lines []string) {
	for _, line := range lines {
		name, rest, isDetail := strings.Cut(line, "detail ")
		if isDetail && name == "" {
			w.logger.Info("trace: detail ", w.label, " ", rest)
		} else {
			w.logger.Info("trace: ", w.label, " ", line)
		}
	}
}

// stall logs one line of the stall log, with the connection's name last.
func (w *connWatch) stall(args ...any) {
	w.stalled.Store(true)
	w.logger.Info(append(append([]any{"stall: "}, args...), "; ", w.label)...)
}

func (w *connWatch) sample(now time.Time) {
	stats := w.quicConn.ConnectionStats()
	w.access.Lock()
	w.samples[w.next] = connSample{at: now, stats: stats}
	w.next = (w.next + 1) % connSamples
	w.count = min(w.count+1, connSamples)
	var oldest time.Time
	var destination M.Socksaddr
	var pending int
	for stream, addr := range w.streams {
		stamp := stream.writing.Load()
		if stamp == 0 {
			continue
		}
		began := w.start.Add(time.Duration(stamp - 1))
		if now.Sub(began) < streamSlowAfter {
			continue
		}
		pending++
		if stamp != stream.reported && (oldest.IsZero() || began.Before(oldest)) {
			oldest, destination = began, addr
		}
		stream.reported = stamp
	}
	w.access.Unlock()
	w.traceStep(now, stats)
	// At most one line per sample regardless of the number of blocked streams.
	if !oldest.IsZero() {
		w.stall("TCP write pending to ", destination, " for ", now.Sub(oldest).Round(100*time.Millisecond),
			" (", pending, " slow writes); ", w.activity(oldest))
	}
}

// setSender records the controller now installed (path selection installs a
// new one after a switch).
func (w *connWatch) setSender(cc quicCongestion.CongestionControlEx) {
	if w == nil || cc == nil {
		return
	}
	w.writesAccess.Lock()
	defer w.writesAccess.Unlock()
	w.sender.Store(&senderBox{cc: cc})
	w.noteWrites()
}

// since returns the latest sample taken at or before t, else the oldest kept.
func (w *connWatch) since(t time.Time) connSample {
	w.access.Lock()
	defer w.access.Unlock()
	var found connSample
	for i := 1; i <= w.count; i++ {
		sample := w.samples[(w.next-i+connSamples)%connSamples]
		found = sample
		if !sample.at.After(t) {
			break
		}
	}
	return found
}

// activity describes what the connection did from t until now.
func (w *connWatch) activity(t time.Time) string {
	start := w.since(t)
	now := w.quicConn.ConnectionStats()
	line := fmt.Sprintf("connection over the last %v: received %d packets (%d KiB), sent %d, lost %d; rtt latest %v smoothed %v",
		time.Since(start.at).Round(100*time.Millisecond),
		saturatingSub(now.PacketsReceived, start.stats.PacketsReceived),
		saturatingSub(now.BytesReceived, start.stats.BytesReceived)/1024,
		saturatingSub(now.PacketsSent, start.stats.PacketsSent),
		saturatingSub(now.PacketsLost, start.stats.PacketsLost),
		now.LatestRTT.Round(time.Millisecond), now.SmoothedRTT.Round(time.Millisecond))
	line += fmt.Sprintf("; QUIC tx %d B rx %d B", saturatingSub(now.BytesSent, start.stats.BytesSent), saturatingSub(now.BytesReceived, start.stats.BytesReceived))
	if box := w.sender.Load(); box != nil {
		if state, ok := congestion.StateOf(box.cc); ok {
			line += "; sender " + state.String()
		}
	}
	return line
}

// streamWait is one stream's wait for an answer to its last write.
type streamWait struct {
	watch    *connWatch
	replies  *connWatch   // of the download connection, if separate (split_ut.go)
	writing  atomic.Int64 // nanoseconds since watch.start + 1; zero outside Write
	reported int64        // last reported start; guarded by watch.access

	access    sync.Mutex
	since     time.Time // last write while not answered; zero: not waiting
	requestAt time.Time
	replyAt   time.Time // server reply; zero until it came
}

// answers is the connection that brings the answers.
func (s *streamWait) answers() *connWatch {
	if s.replies != nil {
		return s.replies
	}
	return s.watch
}

func (s *streamWait) register(destination M.Socksaddr) {
	if w := s.watch; w != nil {
		w.access.Lock()
		w.streams[s] = destination
		w.access.Unlock()
	}
}

func (s *streamWait) unregister() {
	if w := s.watch; w != nil {
		w.access.Lock()
		delete(w.streams, s)
		w.access.Unlock()
	}
}

// An incoming reply may clear since while Write is still outstanding.
// Track the call separately from response timing and do not log payloads.
func (s *streamWait) beginWrite(now time.Time) {
	if w := s.watch; w != nil {
		s.wrote(now)
		s.writing.Store(int64(now.Sub(w.start)) + 1)
	}
}

func (s *streamWait) endWrite(destination M.Socksaddr, n, size int, err error) {
	w := s.watch
	if w == nil {
		return
	}
	stamp := s.writing.Swap(0)
	w.written.Add(uint64(n))
	began := w.start.Add(time.Duration(stamp - 1))
	if elapsed := time.Since(began); stamp != 0 && elapsed >= streamSlowAfter {
		w.stall("TCP write finished to ", destination, " after ", elapsed.Round(100*time.Millisecond),
			" (", n, "/", size, " B, error=", err, "); ", w.activity(began))
	}
}

func (s *streamWait) wrote(now time.Time) {
	if s.watch == nil {
		return
	}
	s.access.Lock()
	if s.requestAt.IsZero() {
		s.requestAt = now
	}
	s.since = now
	s.access.Unlock()
}

// replied: the server's reply to the request (it dialled the target, or not).
func (s *streamWait) replied(destination M.Socksaddr, ok bool, message string) {
	if s.watch == nil {
		return
	}
	now := time.Now()
	s.access.Lock()
	s.replyAt = now
	requestAt := s.requestAt
	s.access.Unlock()
	if requestAt.IsZero() {
		return
	}
	wait := now.Sub(requestAt)
	if wait < streamSlowAfter && ok {
		return
	}
	result := "ok"
	if !ok {
		result = "refused: " + message
	}
	s.answers().stall("stream to ", destination, ": server reply after ", wait.Round(100*time.Millisecond),
		" (", result, "); ", s.answers().activity(requestAt))
}

// received: data arrived, which answers the last write.
func (s *streamWait) received(destination M.Socksaddr) {
	if s.watch == nil {
		return
	}
	s.access.Lock()
	since, replyAt, requestAt := s.since, s.replyAt, s.requestAt
	s.since = time.Time{}
	s.access.Unlock()
	if since.IsZero() {
		return
	}
	wait := time.Since(since)
	if wait < streamSlowAfter {
		return
	}
	s.answers().stall("stream to ", destination, ": data ", wait.Round(100*time.Millisecond),
		" after its last write", s.replyNote(since, replyAt, requestAt), "; ", s.answers().activity(since))
}

func (s *streamWait) closed(destination M.Socksaddr) {
	if s.watch == nil {
		return
	}
	s.access.Lock()
	since, replyAt, requestAt := s.since, s.replyAt, s.requestAt
	s.since = time.Time{}
	s.access.Unlock()
	if since.IsZero() {
		return
	}
	wait := time.Since(since)
	if wait < streamSlowAfter {
		return
	}
	s.answers().stall("stream to ", destination, ": closed ", wait.Round(100*time.Millisecond),
		" after its last write without data", s.replyNote(since, replyAt, requestAt), "; ", s.answers().activity(since))
}

func (s *streamWait) replyNote(since, replyAt, requestAt time.Time) string {
	switch {
	case replyAt.IsZero():
		return " (no server reply yet)"
	case !since.After(requestAt):
		return fmt.Sprintf(" (the request; server reply after %v)", replyAt.Sub(requestAt).Round(100*time.Millisecond))
	default:
		return ""
	}
}
