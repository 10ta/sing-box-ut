package hachimi

// Measured path selection (docs/hachimi.md): the
// route to a server can depend on the client's source port alone, so the
// client keeps a few candidate sockets, measures each with QUIC path probes
// (PATH_CHALLENGE / PATH_RESPONSE, no wire change) and migrates the
// connection to a clearly faster one. Streams and UDP sessions stay on the
// same QUIC connection. The server needs nothing: hachimi and Hysteria 2
// servers answer probes from any address and follow the client.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sagernet/quic-go"
	quicCongestion "github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

const (
	defaultPathCandidates    = 3
	defaultPathProbeInterval = time.Second
	defaultPathMargin        = 20 * time.Millisecond

	// Spare connection IDs bound the candidates: the client allows the
	// server 4 IDs (1 in use), 2 with the Chrome parrot.
	maxPathCandidates       = 3
	maxPathCandidatesParrot = 1

	pathWindow          = 20 // samples kept per path
	pathMinSamples      = 8  // answered probes before a candidate is compared
	pathCurrentMin      = 3  // samples of the current path before comparing
	pathStreak          = 3  // consecutive evaluations a candidate must win
	pathSettleRounds    = 3  // rounds after a switch without evaluation
	pathRTTShare        = 0.15
	pathIdleAfter       = 30 * time.Second
	pathProbeTimeoutMin = 300 * time.Millisecond
	pathProbeTimeoutMax = 2 * time.Second
	pathProbeTimeout0   = time.Second // before a path has samples
	pathRedrawFirst     = 10 * time.Second
	pathRedrawMax       = 5 * time.Minute
	pathMaxRedraws      = 64 // retired sockets stay parked until the connection ends
	pathSummaryEvery    = time.Minute
	pathTraceFor        = 20 * time.Second

	// A new candidate is probed at this interval until it has the samples it
	// needs to win, so that a slow route is left in a second or two.
	pathNewInterval = 100 * time.Millisecond
	pathNewSamples  = pathMinSamples + pathStreak - 1
	// The server keeps 3 paths besides the one in use and ignores another
	// until one of them has been silent for 5 s (quic-go: maxPaths,
	// pathTimeout). So a candidate that takes the place of another gets no
	// answer at first: that is not loss, for this long at most.
	pathNewFor = 10 * time.Second
	// Re-draws in search of a better route; the rest of pathMaxRedraws is
	// kept for candidates that fail.
	pathMaxSearch = pathMaxRedraws / 2
)

type PathSelectionOptions struct {
	Enabled       bool
	Candidates    int
	ProbeInterval time.Duration
	Margin        time.Duration
}

func (o *PathSelectionOptions) normalize(chromeParrot bool) error {
	if !o.Enabled {
		return nil
	}
	limit := maxPathCandidates
	if chromeParrot {
		limit = maxPathCandidatesParrot
	}
	if o.Candidates == 0 {
		o.Candidates = min(defaultPathCandidates, limit)
	}
	if o.Candidates < 1 || o.Candidates > limit {
		if chromeParrot {
			return E.New("path_selection: candidates must be 1 with the Chrome parrot (it leaves the server one spare connection ID); set disable_chrome_parrot for up to ", maxPathCandidates)
		}
		return E.New("path_selection: candidates must be between 1 and ", limit)
	}
	if o.ProbeInterval == 0 {
		o.ProbeInterval = defaultPathProbeInterval
	}
	if o.ProbeInterval < 100*time.Millisecond || o.ProbeInterval > time.Minute {
		return E.New("path_selection: probe_interval must be between 100ms and 1m")
	}
	if o.Margin == 0 {
		o.Margin = defaultPathMargin
	}
	if o.Margin < 0 || o.Margin > time.Second {
		return E.New("path_selection: margin must be between 0 and 1s")
	}
	return nil
}

// plainPathConn hides the handshake socket's file descriptor from quic-go.
// A connection picks ECN (and batched socket I/O) once, from the socket it
// was dialed on, and keeps sending ECN marks after migrating; a candidate
// socket is a plain net.PacketConn (pathSocket), where quic-go panics on
// ECN. So with path selection every path is plain from the start.
type plainPathConn struct {
	net.Conn
}

// pathBufferSize is the socket buffer size quic-go asks for on the sockets it
// can see (8 MiB). It cannot see the sockets of path selection, so on those
// the system default stayed: 64 KiB on Windows, where uploads with path
// selection on fell to a few Mbit/s while the same server took 40 with it off.
const pathBufferSize = 8 << 20

// raisePathBuffers does for a socket hidden from quic-go what quic-go does
// for the sockets it sees: it walks the dialer's wrappers (Upstream) down to
// the one that can set buffer sizes (*net.UDPConn) and asks for
// pathBufferSize both ways. Errors are ignored, as quic-go does: the system
// may cap the size (Linux: net.core.rmem_max / wmem_max).
func raisePathBuffers(conn any) {
	for range 16 {
		if buffers, ok := conn.(interface {
			SetReadBuffer(bytes int) error
			SetWriteBuffer(bytes int) error
		}); ok {
			_ = buffers.SetReadBuffer(pathBufferSize)
			_ = buffers.SetWriteBuffer(pathBufferSize)
			return
		}
		wrapper, ok := conn.(interface{ Upstream() any })
		if !ok {
			return
		}
		conn = wrapper.Upstream()
	}
}

// pathSocket is a candidate's UDP socket as its quic.Transport sees it.
// quic-go closes every connection registered on a Transport when the
// Transport is closed or its socket fails, and a connection stays registered
// on every Transport it ever probed. So a candidate that is given up is
// parked instead: its socket is closed, reads block until the connection
// ends, writes are dropped. A read error on a socket that is not the active
// path parks it the same way rather than ending the connection.
type pathSocket struct {
	conn       net.Conn
	remote     net.Addr
	transition sync.Mutex // serialize switching with retirement on a read error
	active     bool       // guarded by transition
	retired    atomic.Bool
	done       chan struct{}
	closeOnce  sync.Once
}

func newPathSocket(conn net.Conn) *pathSocket {
	if syscallConn, isSyscall := conn.(syscall.Conn); isSyscall {
		if rawConn, err := syscallConn.SyscallConn(); err == nil {
			quic.SetDesiredBufferSizes(rawConn)
		}
	}
	return &pathSocket{conn: conn, remote: conn.RemoteAddr(), done: make(chan struct{})}
}

func (s *pathSocket) closed() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *pathSocket) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		if s.retired.Load() {
			<-s.done
			return 0, nil, net.ErrClosed
		}
		n, err := s.conn.Read(p)
		if err == nil {
			return n, s.remote, nil
		}
		if s.closed() {
			return 0, nil, net.ErrClosed
		}
		if !s.retire() {
			return n, s.remote, err
		}
	}
}

func (s *pathSocket) WriteTo(p []byte, _ net.Addr) (int, error) {
	if s.retired.Load() {
		return len(p), nil
	}
	n, err := s.conn.Write(p)
	if err != nil {
		s.transition.Lock()
		active := s.active
		s.transition.Unlock()
		if !active {
			return len(p), nil
		}
	}
	return n, err
}

// A successful probe doesn't pin a socket: a read error can still park it
// before Switch. Never select a parked socket (its writes are discarded),
// or park one whose switch has just been accepted by quic-go. Switch only
// queues a path change; no socket I/O runs under this lock.
func (s *pathSocket) activate(switchPath func() error) error {
	s.transition.Lock()
	defer s.transition.Unlock()
	if s.retired.Load() {
		return net.ErrClosed
	}
	if err := switchPath(); err != nil {
		return err
	}
	s.active = true
	return nil
}

func (s *pathSocket) deactivate() {
	s.transition.Lock()
	s.active = false
	s.transition.Unlock()
}

// False means the socket is active: surface its error instead of parking it.
func (s *pathSocket) retire() bool {
	s.transition.Lock()
	if s.active {
		s.transition.Unlock()
		return false
	}
	closeSocket := !s.retired.Swap(true)
	s.transition.Unlock()
	if closeSocket {
		_ = s.conn.Close()
	}
	return true
}

func (s *pathSocket) Close() error {
	s.closeOnce.Do(func() {
		s.transition.Lock()
		s.retired.Store(true)
		s.transition.Unlock()
		close(s.done)
		_ = s.conn.Close()
	})
	return nil
}

func (s *pathSocket) LocalAddr() net.Addr                { return s.conn.LocalAddr() }
func (s *pathSocket) SetDeadline(t time.Time) error      { return s.conn.SetDeadline(t) }
func (s *pathSocket) SetReadDeadline(t time.Time) error  { return s.conn.SetReadDeadline(t) }
func (s *pathSocket) SetWriteDeadline(t time.Time) error { return s.conn.SetWriteDeadline(t) }

// pathSamples is a sliding window of probe results; lost = no answer
// within the probe timeout.
type pathSamples struct {
	rtt  []time.Duration // 0 = lost
	next int
	seen time.Duration // the last reading addReading was given
}

func (w *pathSamples) add(rtt time.Duration) {
	if len(w.rtt) < pathWindow {
		w.rtt = append(w.rtt, rtt)
		return
	}
	w.rtt[w.next] = rtt
	w.next = (w.next + 1) % pathWindow
}

// addReading takes the connection's latest RTT, which is read once per round
// and stays the same while nothing is acknowledged. A repeated reading only
// fills up to pathCurrentMin samples: counted every round, a single outlier
// on a nearly idle connection would become the median and move it to another
// path. After a reset it still belongs to the path before. queue is the part
// of the reading that is not the path's (ownQueue).
func (w *pathSamples) addReading(rtt, queue time.Duration) {
	if answered := w.answered(); rtt == w.seen && (answered == 0 || answered >= pathCurrentMin) {
		return
	}
	w.seen = rtt
	w.add(max(rtt-queue, 1))
}

func (w *pathSamples) reset() {
	w.rtt = w.rtt[:0]
	w.next = 0
}

func (w *pathSamples) answered() int {
	count := 0
	for _, rtt := range w.rtt {
		if rtt > 0 {
			count++
		}
	}
	return count
}

func (w *pathSamples) median() time.Duration {
	answered := make([]time.Duration, 0, len(w.rtt))
	for _, rtt := range w.rtt {
		if rtt > 0 {
			answered = append(answered, rtt)
		}
	}
	if len(answered) == 0 {
		return 0
	}
	slices.Sort(answered)
	return answered[len(answered)/2]
}

func (w *pathSamples) loss() float64 {
	if len(w.rtt) == 0 {
		return 0
	}
	return float64(len(w.rtt)-w.answered()) / float64(len(w.rtt))
}

// pathWins tells whether a candidate beats the current path: its median RTT,
// plus 10 ms per % of loss above the current path's, must be lower than the
// current RTT (pathSamples.low) by max(15 %, margin). Loss can only hold a candidate back:
// the current path's loss is measured on real traffic, which under a
// saturating upload includes congestion loss that idle probes never see, so
// it must not make a candidate look better.
func pathWins(median time.Duration, loss float64, currentRTT time.Duration, currentLoss float64, margin time.Duration) (bool, time.Duration) {
	need := max(time.Duration(float64(currentRTT)*pathRTTShare), margin)
	effective := median + time.Duration(max(0, loss-currentLoss)*float64(time.Second))
	return effective <= currentRTT-need, effective
}

func (w *pathSamples) probeTimeout() time.Duration {
	if w.answered() < pathCurrentMin {
		return pathProbeTimeout0
	}
	return min(max(2*w.median(), pathProbeTimeoutMin), pathProbeTimeoutMax)
}

// score orders paths for re-drawing: median RTT plus 10 ms per % of loss.
func pathScore(median time.Duration, loss float64) time.Duration {
	return median + time.Duration(loss*float64(time.Second))
}

type pathCandidate struct {
	socket    *pathSocket
	transport *quic.Transport
	path      *quic.Path
	samples   pathSamples
	warm      bool // answered once; that probe is not counted: it may have waited for a connection ID
	lastOK    bool
	probing   bool // a probe is under way: quic-go cannot switch to the path
	sampled   bool // has a sample evaluate has not seen
	since     time.Time
	streak    int
	label     string
}

// isNew: still to be measured, at pathNewInterval.
func (p *pathCandidate) isNew(now time.Time) bool {
	return len(p.samples.rtt) < pathNewSamples && now.Sub(p.since) < pathNewFor && !p.socket.retired.Load()
}

func (p *pathCandidate) String() string {
	return p.label
}

type pathProbeResult struct {
	candidate *pathCandidate
	rtt       time.Duration
	err       error
}

type pathSelector struct {
	client   *Client
	quicConn *quic.Conn
	options  PathSelectionOptions
	ctx      context.Context

	// Switch schedules an asynchronous replacement of quic-go's sendConn.
	// InitialPacketSize and RemoteAddr read that pointer. Capture both before
	// the first switch: all paths use the same codec and server (no hopping).
	initialSize quicCongestion.ByteCount
	remote      M.Socksaddr
	pathAddr    *atomic.Pointer[pathLocalAddr]

	current    *pathCandidate // nil: the handshake path
	curSamples pathSamples    // the connection's latest RTT, one per round
	curSent    []uint64       // packets sent per round
	curLost    []uint64       // packets lost per round
	candidates []*pathCandidate
	retired    []*pathCandidate
	results    chan pathProbeResult
	nextFull   time.Time // the next round for everything but new candidates
	idle       bool

	lastSent, lastLost uint64
	lastTraffic        time.Time
	activity           *pathActivity
	settleUntil        time.Time
	redrawWait         time.Duration
	redrawAt           time.Time
	redraws            int
	switches           int
	nextLabel          int
	summaryAt          time.Time

	// After a switch, with hachimi_trace: the new sender and connection
	// counters, logged each round until traceUntil to distinguish migration
	// from write stalls.
	sender       quicCongestion.CongestionControlEx
	traceUntil   time.Time
	traceAt      time.Time
	traceStats   quic.ConnectionStats
	traceWritten uint64

	watch *connWatch // the stall log's view of the sender (stall.go)

	// Of the current path, see paths_account_ut.go.
	using quicCongestion.CongestionControlEx
	stats *FECStats // nil without FEC
}

// Only application I/O sets this bit. QUIC ACKs, path probes, retries and
// keepalives must not extend the idle window. Coalesce concurrent streams
// until the next round; no clock reads or logger are needed on the data path.
type pathActivity struct{ pending atomic.Bool }

func (a *pathActivity) mark() {
	if a != nil && !a.pending.Load() {
		a.pending.Store(true)
	}
}

func (s *pathSelector) active(now time.Time) bool {
	if s.activity.pending.Swap(false) {
		s.lastTraffic = now
	}
	return now.Sub(s.lastTraffic) <= pathIdleAfter
}

func (c *Client) startPathSelection(conn *clientQUICConnection, sender quicCongestion.CongestionControlEx) {
	quicConn := conn.quicConn
	s := &pathSelector{
		client:      c,
		quicConn:    quicConn,
		options:     c.pathSelection,
		ctx:         quicConn.Context(),
		watch:       conn.watch,
		activity:    conn.activity,
		initialSize: quicConn.InitialPacketSize(),
		remote:      M.SocksaddrFromNet(quicConn.RemoteAddr()).Unwrap(),
		pathAddr:    &conn.pathAddr,
		results:     make(chan pathProbeResult),
		using:       sender,
		stats:       fecStatsOf(conn.rawConn),
	}
	go s.run()
}

func (s *pathSelector) logf(debug bool, format string, args ...any) {
	if s.client.logger == nil {
		return
	}
	message := "path selection: " + fmt.Sprintf(format, args...)
	if s.watch != nil {
		message += "; " + s.watch.label
	}
	if debug {
		s.client.logger.Debug(message)
	} else {
		s.client.logger.Info(message)
	}
}

func (s *pathSelector) run() {
	defer s.cleanup()
	now := time.Now()
	s.lastTraffic = now
	s.summaryAt = now.Add(pathSummaryEvery)
	s.nextFull = now.Add(s.options.ProbeInterval)
	for len(s.candidates) < s.options.Candidates {
		if err := s.addCandidate(); err != nil {
			if s.ctx.Err() == nil {
				s.logf(false, "off for this connection: %v", err)
			}
			return
		}
	}
	timer := time.NewTimer(time.Until(s.nextRound(now)))
	defer timer.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-timer.C:
		}
		roundStart := time.Now()
		s.round(roundStart)
		timer.Reset(max(time.Until(s.nextRound(roundStart)), 0))
	}
}

func (s *pathSelector) hasNew(now time.Time) bool {
	return slices.ContainsFunc(s.candidates, func(candidate *pathCandidate) bool { return candidate.isNew(now) })
}

// nextRound is when the round after the one at now begins.
func (s *pathSelector) nextRound(now time.Time) time.Time {
	if next := now.Add(pathNewInterval); !s.idle && s.hasNew(now) && next.Before(s.nextFull) {
		return next
	}
	return s.nextFull
}

func (s *pathSelector) cleanup() {
	<-s.ctx.Done()
	for _, candidate := range slices.Concat(s.candidates, s.retired, []*pathCandidate{s.current}) {
		if candidate == nil {
			continue
		}
		_ = candidate.socket.Close()
		_ = candidate.transport.Close()
	}
}

func (s *pathSelector) addCandidate() error {
	conn, err := s.client.dialer.DialContext(s.ctx, N.NetworkUDP, s.remote)
	if err != nil {
		return E.Cause(err, "open candidate socket")
	}
	raisePathBuffers(conn)
	if s.client.meowFEC {
		// Each path is a FEC stream of its own (the server keeps one per
		// source address); the client's figures start it measured.
		fecConn := newFECClientConn(conn, s.client.meowPassword, &s.client.fecMemory, s.client.trace)
		fecConn.limiter = s.client.congestion.Limiter
		conn = fecConn
	}
	socket := newPathSocket(conn)
	transport := &quic.Transport{
		Conn:        socket,
		PacketCodec: s.client.packetCodec(),
		// The handshake transport is single-use, and quic-go gives a
		// single-use dialer empty source connection IDs (the Chrome parrot
		// too). A candidate must parse short headers the same way, or it
		// drops every PATH_RESPONSE.
		ConnectionIDGenerator: quic.ZeroLengthConnectionIDGenerator{},
	}
	path, err := s.quicConn.AddPath(transport)
	if err != nil {
		_ = socket.Close()
		_ = transport.Close()
		return err
	}
	s.nextLabel++
	s.candidates = append(s.candidates, &pathCandidate{
		socket:    socket,
		transport: transport,
		path:      path,
		label:     fmt.Sprintf("#%d %s", s.nextLabel, conn.LocalAddr()),
		since:     time.Now(),
	})
	return nil
}

// round runs every ProbeInterval for the whole selection, and in between for
// new candidates alone.
func (s *pathSelector) round(now time.Time) {
	full := !now.Before(s.nextFull)
	stats := s.quicConn.ConnectionStats()
	var sent, lost uint64
	if full {
		s.nextFull = now.Add(s.options.ProbeInterval)
		if now.Before(s.traceUntil) {
			s.trace(now, stats)
		}
		sent = saturatingSub(stats.PacketsSent, s.lastSent)
		lost = saturatingSub(stats.PacketsLost, s.lastLost)
		s.lastSent, s.lastLost = stats.PacketsSent, stats.PacketsLost
	}
	s.idle = !s.active(now)
	if s.idle {
		for _, candidate := range s.candidates {
			candidate.streak = 0
		}
		return
	}

	// A connection that has not switched has only ever had the RTT of the
	// path it is on: its first samples need not wait for full rounds.
	if stats.LatestRTT > 0 && (full || s.switches == 0 && s.curSamples.answered() < pathCurrentMin) {
		s.curSamples.addReading(stats.LatestRTT, s.ownQueue(now, stats.LatestRTT))
	}
	if full {
		s.curSent = appendWindow(s.curSent, sent)
		s.curLost = appendWindow(s.curLost, lost)
	}

	for len(s.candidates) < s.options.Candidates {
		if err := s.addCandidate(); err != nil {
			s.logf(true, "candidate: %v", err)
			break
		}
	}
	s.probe(now, full)

	if !now.Before(s.settleUntil) {
		s.evaluate()
	}
	s.redraw(now)
	s.search(now)
	if !full {
		return
	}
	if now.After(s.summaryAt) {
		s.summaryAt = now.Add(pathSummaryEvery)
		s.logf(false, "%s", s.describe())
	} else {
		s.logf(true, "%s", s.describe())
	}
}

// trace logs, for pathTraceFor after a switch, what the connection did since
// the last line and the new sender's state.
func (s *pathSelector) trace(now time.Time, stats quic.ConnectionStats) {
	last := s.traceStats
	s.traceStats = stats
	line := fmt.Sprintf("after switch +%v: sent %d packets, received %d, lost %d; rtt latest %v smoothed %v; cwnd %d KiB",
		now.Sub(s.traceAt).Round(100*time.Millisecond),
		saturatingSub(stats.PacketsSent, last.PacketsSent), saturatingSub(stats.PacketsReceived, last.PacketsReceived),
		saturatingSub(stats.PacketsLost, last.PacketsLost),
		stats.LatestRTT.Round(time.Millisecond), stats.SmoothedRTT.Round(time.Millisecond), stats.CongestionWindow/1024)
	line += fmt.Sprintf("; QUIC tx %d B rx %d B", saturatingSub(stats.BytesSent, last.BytesSent), saturatingSub(stats.BytesReceived, last.BytesReceived))
	if s.watch != nil {
		written := s.watch.written.Load()
		line += fmt.Sprintf("; TCP writes completed %d B", saturatingSub(written, s.traceWritten))
		s.traceWritten = written
	}
	if s.sender != nil {
		if state, ok := congestion.StateOf(s.sender); ok {
			line += "; sender " + state.String()
		} else {
			line += "; sender has no state yet"
		}
	}
	s.logf(false, "%s", line)
}

// probe sends one probe to every candidate that has none under way, or only
// to the new ones, and waits for the answers; while there are new ones only
// until the next round, so that a slow route does not hold up the samples of
// a fast one.
func (s *pathSelector) probe(now time.Time, full bool) {
	pending := 0
	for _, candidate := range s.candidates {
		if candidate.probing {
			pending++
			continue
		}
		if candidate.socket.retired.Load() || !full && !candidate.isNew(now) {
			continue
		}
		candidate.probing = true
		pending++
		timeout := candidate.samples.probeTimeout()
		go func() {
			ctx, cancel := context.WithTimeout(s.ctx, timeout)
			defer cancel()
			start := time.Now()
			err := candidate.path.Probe(ctx)
			select {
			case s.results <- pathProbeResult{candidate, time.Since(start), err}:
			case <-s.ctx.Done():
			}
		}()
	}
	var next <-chan time.Time
	if s.hasNew(now) {
		timer := time.NewTimer(pathNewInterval)
		defer timer.Stop()
		next = timer.C
	}
	for pending > 0 {
		select {
		case result := <-s.results:
			result.candidate.probed(result.rtt, result.err)
			pending--
		case <-next:
			return
		case <-s.ctx.Done():
			return
		}
	}
}

func (p *pathCandidate) probed(rtt time.Duration, err error) {
	p.probing = false
	p.lastOK = err == nil
	if !p.warm {
		// The server may not have had room for the path yet.
		p.warm = err == nil || time.Since(p.since) >= pathNewFor
		return
	}
	if err != nil {
		if !errors.Is(err, context.DeadlineExceeded) {
			return
		}
		rtt = 0
	}
	p.samples.add(rtt)
	p.sampled = true
}

// missedLoss is what QUIC had to send again.
func (s *pathSelector) missedLoss() float64 {
	var sent, lost uint64
	for i := range s.curSent {
		sent += s.curSent[i]
		lost += s.curLost[i]
	}
	if sent == 0 {
		return 0
	}
	return min(float64(lost)/float64(sent), 1)
}

func (s *pathSelector) evaluate() {
	if s.curSamples.answered() < pathCurrentMin || s.ctx.Err() != nil {
		return
	}
	currentRTT := s.curSamples.low()
	currentLoss := s.currentLoss()
	var best *pathCandidate
	var bestEffective time.Duration
	for _, candidate := range s.candidates {
		if candidate.probing || !candidate.sampled {
			continue // judged once per sample
		}
		candidate.sampled = false
		if candidate.socket.retired.Load() || candidate.samples.answered() < pathMinSamples || !candidate.lastOK {
			candidate.streak = 0
			continue
		}
		wins, effective := pathWins(candidate.samples.median(), candidate.samples.loss(), currentRTT, currentLoss, s.options.Margin)
		if wins {
			candidate.streak++
		} else {
			candidate.streak = 0
		}
		if candidate.streak >= pathStreak && (best == nil || effective < bestEffective) {
			best, bestEffective = candidate, effective
		}
	}
	if best != nil {
		s.switchTo(best, currentRTT, currentLoss)
	}
}

func (s *pathSelector) switchTo(next *pathCandidate, currentRTT time.Duration, currentLoss float64) {
	if err := next.socket.activate(next.path.Switch); err != nil {
		next.streak = 0
		s.logf(true, "switch to %s: %v", next, err)
		return
	}
	s.watch.tracePath(next.socket.conn)
	s.pathAddr.Store(&pathLocalAddr{next.socket.LocalAddr()})
	// quic-go resets its own controller on migration but keeps an injected
	// one, which still holds the old path's minimum RTT and bandwidth.
	cc := pathCongestion(s.client.congestion, s.remote)
	cc.Delays, cc.PathLoss = delaysOf(next.socket.conn), pathLossOf(next.socket.conn)
	s.sender = congestion.NewSender(s.initialSize, cc)
	s.quicConn.SetCongestionControl(s.sender)
	s.using, s.stats = s.sender, fecStatsOf(next.socket.conn)
	s.watch.setSender(s.sender)
	s.traceAt = time.Now()
	if s.client.trace {
		s.traceUntil = s.traceAt.Add(pathTraceFor)
	}
	s.traceStats = s.quicConn.ConnectionStats()
	if s.watch != nil {
		s.traceWritten = s.watch.written.Load()
	}
	s.logf(false, "switched to %s: %v → %v, loss %.1f%% → %.1f%%",
		next, currentRTT.Round(time.Millisecond), next.samples.median().Round(time.Millisecond),
		currentLoss*100, next.samples.loss()*100)
	previous := s.current
	s.current = next
	s.candidates = slices.DeleteFunc(s.candidates, func(candidate *pathCandidate) bool { return candidate == next })
	if previous != nil {
		// stays a candidate: switching back needs no new socket
		previous.socket.deactivate()
		previous.samples.reset()
		previous.streak = 0
		previous.warm = false
		s.candidates = append(s.candidates, previous)
	}
	for _, candidate := range s.candidates {
		candidate.streak = 0
	}
	s.curSamples.reset()
	s.curSent = s.curSent[:0]
	s.curLost = s.curLost[:0]
	s.settleUntil = s.traceAt.Add(pathSettleRounds * s.options.ProbeInterval)
	s.redrawWait = 0
	s.redrawAt = time.Time{}
	s.switches++
	if s.client.onPathSwitch != nil {
		s.client.onPathSwitch()
	}
}

// redraw replaces a candidate that is clearly worse than the best path with
// a socket on a new source port, at most once per redrawWait (10 s, doubling
// up to 5 min, reset by a switch). A candidate whose socket failed counts as
// worst.
func (s *pathSelector) redraw(now time.Time) {
	if now.Before(s.redrawAt) || s.redraws >= pathMaxRedraws {
		return
	}
	var best time.Duration
	if s.curSamples.answered() >= pathCurrentMin {
		best = pathScore(s.curSamples.low(), s.currentLoss())
	}
	for _, candidate := range s.candidates {
		if len(candidate.samples.rtt) == pathWindow && candidate.samples.answered() > 0 {
			score := pathScore(candidate.samples.median(), candidate.samples.loss())
			if best == 0 || score < best {
				best = score
			}
		}
	}
	var worst *pathCandidate
	var worstScore time.Duration
	for _, candidate := range s.candidates {
		if candidate.probing {
			continue
		}
		var score time.Duration
		switch {
		case candidate.socket.retired.Load():
			score = math.MaxInt64
		case len(candidate.samples.rtt) < pathWindow:
			continue
		case candidate.samples.answered() == 0:
			score = math.MaxInt64 - 1
		default:
			score = pathScore(candidate.samples.median(), candidate.samples.loss())
		}
		if score > worstScore {
			worst, worstScore = candidate, score
		}
	}
	if worst == nil || best == 0 {
		return
	}
	if !worst.socket.retired.Load() && worstScore <= best+max(time.Duration(float64(best)*pathRTTShare), s.options.Margin) {
		return
	}
	s.replace(worst)
	s.delayRedraw(now)
	s.logf(true, "re-drew %s (score %v, best %v), next in %v", worst, worstScore.Round(time.Millisecond), best.Round(time.Millisecond), s.redrawWait)
}

// search re-draws the candidates that have been measured and do not beat the
// current path, all but the best of them. The current path and all candidates
// can be equally slow, which nothing measured here can tell from equally
// fast; the only way to know is to draw again. Each search is less likely to
// find something than the one before, so they follow the growing waits of
// redraw.
func (s *pathSelector) search(now time.Time) {
	if now.Before(s.redrawAt) || now.Before(s.settleUntil) || s.redraws >= pathMaxSearch ||
		s.curSamples.answered() < pathCurrentMin || len(s.candidates) == 0 {
		return
	}
	score := func(candidate *pathCandidate) time.Duration {
		return pathScore(candidate.samples.median(), candidate.samples.loss())
	}
	for _, candidate := range s.candidates {
		if candidate.probing || candidate.streak > 0 || candidate.samples.answered() < pathMinSamples {
			return
		}
	}
	ranked := slices.SortedFunc(slices.Values(s.candidates), func(a, b *pathCandidate) int {
		return cmp.Compare(score(a), score(b))
	})
	if len(ranked) > 1 {
		ranked = ranked[1:]
	}
	for _, candidate := range ranked {
		s.replace(candidate)
	}
	s.delayRedraw(now)
	s.logf(true, "no candidate beats the current path: re-drew %d, next in %v", len(ranked), s.redrawWait)
}

func (s *pathSelector) delayRedraw(now time.Time) {
	s.redrawWait = min(max(2*s.redrawWait, pathRedrawFirst), pathRedrawMax)
	s.redrawAt = now.Add(s.redrawWait)
}

func (s *pathSelector) replace(old *pathCandidate) {
	_ = old.path.Close()
	old.socket.retire()
	s.candidates = slices.DeleteFunc(s.candidates, func(candidate *pathCandidate) bool { return candidate == old })
	s.retired = append(s.retired, old)
	s.redraws++
	if err := s.addCandidate(); err != nil {
		s.logf(true, "candidate: %v", err)
	}
}

func (s *pathSelector) describe() string {
	var builder strings.Builder
	current := "handshake path"
	if s.current != nil {
		current = s.current.label
	}
	fmt.Fprintf(&builder, "current %s %v loss %.1f%%", current, s.curSamples.low().Round(time.Millisecond), s.currentLoss()*100)
	for _, candidate := range s.candidates {
		fmt.Fprintf(&builder, "; %s %v loss %.0f%% (%d)", candidate, candidate.samples.median().Round(time.Millisecond), candidate.samples.loss()*100, len(candidate.samples.rtt))
	}
	fmt.Fprintf(&builder, "; switches %d, re-draws %d", s.switches, s.redraws)
	return builder.String()
}

func appendWindow(window []uint64, value uint64) []uint64 {
	if len(window) == pathWindow {
		window = append(window[:0], window[1:]...)
	}
	return append(window, value)
}

func saturatingSub(a, b uint64) uint64 {
	if a < b {
		return 0
	}
	return a - b
}
