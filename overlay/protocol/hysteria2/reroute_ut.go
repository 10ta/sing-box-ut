package hysteria2

import (
	"context"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing-box/common/reroute"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-quic/hysteria2"
	"github.com/sagernet/sing/common/bufio"
	E "github.com/sagernet/sing/common/exceptions"
	F "github.com/sagernet/sing/common/format"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// ut_reroute: a hysteria2 client keeps one QUIC connection, and with it the
// route its socket drew (see common/reroute). A check opens fresh clients,
// each on a socket of its own, measures them and the client in use the same
// way at the same time, and when one is clearly better makes it the client
// for new connections. The old client is told to close its connection once
// its last stream ends (upstream's idle close, SetKeepIdleConnections(false)),
// and is closed after rerouteDrainUT in any case; the others are closed at
// once. Nothing is migrated: connections under way finish where they are.
//
// A timed check runs every interval, only when a proxied connection used the
// outbound since the last one; a quality test from the dashboard checks at
// once, a ut_quality group's timed checks under the same conditions as the
// timer (protocol/group/urltest_ut.go).

const rerouteDrainUT = 10 * time.Minute

var (
	errRerouteNotChosenUT = E.New("ut_reroute: route not chosen")
	errRerouteRetiredUT   = E.New("ut_reroute: route retired")
)

// rerouteClientUT is what the check needs of a *hysteria2.Client.
type rerouteClientUT interface {
	DialConn(ctx context.Context, destination M.Socksaddr) (net.Conn, error)
	ListenPacket(ctx context.Context) (net.PacketConn, error)
	CloseWithError(err error) error
	SetKeepIdleConnections(keep bool)
	CloseIdleConnections()
}

var _ rerouteClientUT = (*hysteria2.Client)(nil)

type rerouteUT struct {
	logger     logger.ContextLogger
	tag        string
	candidates int
	samples    int
	interval   time.Duration
	margin     uint16
	link       string
	probe      reroute.Sampler // loss and round trip by UDP probes; tests replace it
	newClient  func() (rerouteClientUT, error)

	ctx    context.Context // ends when the outbound closes
	cancel context.CancelFunc

	access    sync.Mutex
	current   rerouteClientUT
	keepIdle  bool // as the router last set it; upstream's client starts keeping
	closed    bool
	draining  map[rerouteClientUT]*time.Timer
	switches  int
	lastCheck time.Time

	checking atomic.Bool
	lastUse  atomic.Int64 // unix ns of the last proxied connection
}

// newRerouteUT is nil when options has no ut_reroute.
func newRerouteUT(ctx context.Context, logger logger.ContextLogger, tag string, options option.Hysteria2OutboundOptions, clientOptions hysteria2.ClientOptions, client *hysteria2.Client) (*rerouteUT, error) {
	rerouteOptions := options.UTReroute
	if rerouteOptions == nil {
		return nil, nil
	}
	if options.Realm != nil {
		return nil, E.New("ut_reroute: not with realm, whose route is the one hole punching found")
	}
	r := &rerouteUT{
		logger:     logger,
		tag:        tag,
		candidates: rerouteOptions.Candidates,
		samples:    rerouteOptions.Samples,
		interval:   time.Duration(rerouteOptions.Interval),
		margin:     rerouteOptions.Margin,
		link:       rerouteOptions.URL,
		newClient: func() (rerouteClientUT, error) {
			newClient, err := hysteria2.NewClient(clientOptions)
			if err != nil {
				return nil, err
			}
			return newClient, nil
		},
		current:  client,
		keepIdle: true,
		draining: make(map[rerouteClientUT]*time.Timer),
	}
	if r.candidates == 0 {
		r.candidates = reroute.DefaultCandidates
	}
	if r.candidates < 1 || r.candidates > reroute.MaxCandidates {
		return nil, E.New("ut_reroute: candidates must be from 1 to ", reroute.MaxCandidates)
	}
	if r.samples == 0 {
		r.samples = reroute.DefaultSamples
	}
	if r.samples < 1 || r.samples > reroute.MaxSamples {
		return nil, E.New("ut_reroute: samples must be from 1 to ", reroute.MaxSamples)
	}
	if r.interval == 0 {
		r.interval = reroute.DefaultInterval
	}
	if r.interval < reroute.MinInterval {
		return nil, E.New("ut_reroute: interval must be at least ", reroute.MinInterval)
	}
	if r.margin == 0 {
		r.margin = reroute.DefaultMargin
	}
	probes := rerouteOptions.Probes
	if probes == 0 {
		probes = reroute.DefaultProbes
	}
	if probes < reroute.MinProbes || probes > reroute.MaxProbes {
		return nil, E.New("ut_reroute: probes must be from ", reroute.MinProbes, " to ", reroute.MaxProbes)
	}
	target, err := reroute.ParseProbe(rerouteOptions.Probe)
	if err != nil {
		return nil, E.Cause(err, "ut_reroute")
	}
	r.probe = reroute.NewProbe(target, probes)
	r.ctx, r.cancel = context.WithCancel(ctx)
	return r, nil
}

func (r *rerouteUT) client() rerouteClientUT {
	r.access.Lock()
	defer r.access.Unlock()
	return r.current
}

func (r *rerouteUT) noteUse(ctx context.Context) {
	if reroute.FromConnection(ctx) {
		r.lastUse.Store(time.Now().UnixNano())
	}
}

func (r *rerouteUT) dialConn(ctx context.Context, destination M.Socksaddr) (net.Conn, error) {
	r.noteUse(ctx)
	return r.client().DialConn(ctx, destination)
}

func (r *rerouteUT) listenPacket(ctx context.Context) (net.PacketConn, error) {
	r.noteUse(ctx)
	return r.client().ListenPacket(ctx)
}

func (r *rerouteUT) setKeepIdle(keep bool) {
	r.access.Lock()
	r.keepIdle = keep
	current := r.current
	r.access.Unlock()
	current.SetKeepIdleConnections(keep)
}

func (r *rerouteUT) closeIdle() {
	r.client().CloseIdleConnections()
}

// closeAll closes every client with err; the one in use reconnects on its
// next dial, as upstream's client does after InterfaceUpdated.
func (r *rerouteUT) closeAll(err error) {
	r.access.Lock()
	current := r.current
	draining := r.takeDrainingLocked()
	r.access.Unlock()
	for _, client := range draining {
		client.CloseWithError(err)
	}
	current.CloseWithError(err)
}

func (r *rerouteUT) takeDrainingLocked() []rerouteClientUT {
	clients := make([]rerouteClientUT, 0, len(r.draining))
	for client, timer := range r.draining {
		timer.Stop()
		clients = append(clients, client)
	}
	clear(r.draining)
	return clients
}

func (r *rerouteUT) start() {
	go r.loop()
}

func (r *rerouteUT) close() error {
	r.access.Lock()
	if r.closed {
		r.access.Unlock()
		return nil
	}
	r.closed = true
	r.access.Unlock()
	r.cancel()
	r.closeAll(os.ErrClosed)
	return nil
}

func (r *rerouteUT) loop() {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-ticker.C:
			r.CheckRoutesUT(r.ctx, reroute.NewSampler(r.link, r.samples), false)
		}
	}
}

// due: a proxied connection used the outbound within interval, and the last
// check is about interval old (a tenth less, for the ticker's own drift).
func (r *rerouteUT) due() bool {
	lastUse := r.lastUse.Load()
	if lastUse == 0 || time.Since(time.Unix(0, lastUse)) > r.interval {
		return false
	}
	r.access.Lock()
	defer r.access.Unlock()
	return time.Since(r.lastCheck) >= r.interval-r.interval/10
}

// CheckRoutesUT implements reroute.Checker.
func (r *rerouteUT) CheckRoutesUT(ctx context.Context, sampler reroute.Sampler, force bool) (reroute.Report, bool) {
	if !force && !r.due() {
		return reroute.Report{}, false
	}
	if !r.checking.CompareAndSwap(false, true) {
		return reroute.Report{}, false
	}
	defer r.checking.Store(false)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()

	r.access.Lock()
	if r.closed {
		r.access.Unlock()
		return reroute.Report{}, false
	}
	current := r.current
	r.lastCheck = time.Now()
	r.access.Unlock()

	candidates := make([]rerouteClientUT, 0, r.candidates)
	for range r.candidates {
		candidate, err := r.newClient()
		if err != nil {
			r.logger.Warn("ut_reroute: ", err)
			break
		}
		candidates = append(candidates, candidate)
	}
	closeCandidates := func(except int) {
		for i, candidate := range candidates {
			if i != except {
				candidate.CloseWithError(errRerouteNotChosenUT)
			}
		}
	}
	// The client in use keeps its connection between samples while it is
	// measured, as the fresh ones do: an outbound the route does not use is
	// told to close idle connections, which would make each of its samples
	// pay a handshake.
	current.SetKeepIdleConnections(true)
	clients := append([]rerouteClientUT{current}, candidates...)
	// Loss and round trip by UDP probes; a URL test cannot see loss, which
	// QUIC retransmits. When no probe came back on any route, the server
	// has UDP off or the probe target is out of reach: score by URL tests.
	results, measured := measureRoutesUT(ctx, r.probe, clients)
	if allMeasuredUT(measured) && noneUsableUT(results) && ctx.Err() == nil {
		r.logger.Warn("ut_reroute: no UDP probe came back on any route, measuring by URL tests")
		results, measured = measureRoutesUT(ctx, sampler, clients)
	}

	r.access.Lock()
	if r.closed || r.current != current || ctx.Err() != nil || !allMeasuredUT(measured) {
		keep := r.keepIdle
		stillCurrent := r.current == current
		r.access.Unlock()
		closeCandidates(-1)
		if stillCurrent {
			current.SetKeepIdleConnections(keep)
		}
		return reroute.Report{}, false
	}
	chosen := reroute.Choose(results[0], results[1:], r.margin)
	if chosen >= 0 {
		r.current = candidates[chosen]
		r.switches++
		r.draining[current] = time.AfterFunc(rerouteDrainUT, func() {
			r.retire(current)
		})
	}
	keep := r.keepIdle
	report := reroute.Report{
		Time:       time.Now(),
		Current:    results[0],
		Candidates: results[1:],
		Chosen:     chosen,
		Switches:   r.switches,
	}
	r.access.Unlock()

	closeCandidates(chosen)
	if chosen >= 0 {
		candidates[chosen].SetKeepIdleConnections(keep)
		// Closes the old connection now if nothing uses it, else when the
		// last stream or UDP session on it ends.
		current.SetKeepIdleConnections(false)
		r.logger.Info("ut_reroute: new connections take a new route: ", scoreTextUT(results[1+chosen]), " against ", scoreTextUT(results[0]))
	} else {
		current.SetKeepIdleConnections(keep)
		r.logger.Info("ut_reroute: route kept: ", scoreTextUT(results[0]), "; best of ", len(candidates), " fresh routes: ", bestTextUT(results[1:]))
	}
	reroute.Store(r.tag, report)
	return report, true
}

// retire closes a client that has drained for rerouteDrainUT.
func (r *rerouteUT) retire(client rerouteClientUT) {
	r.access.Lock()
	_, draining := r.draining[client]
	delete(r.draining, client)
	r.access.Unlock()
	if draining {
		client.CloseWithError(errRerouteRetiredUT)
	}
}

// measureRoutesUT measures every client at once.
func measureRoutesUT(ctx context.Context, sampler reroute.Sampler, clients []rerouteClientUT) ([]reroute.Result, []bool) {
	results := make([]reroute.Result, len(clients))
	measured := make([]bool, len(clients))
	var wg sync.WaitGroup
	for i, client := range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], measured[i] = sampler(ctx, rerouteDialerUT{client})
		}()
	}
	wg.Wait()
	return results, measured
}

func noneUsableUT(results []reroute.Result) bool {
	for _, result := range results {
		if result.Usable() {
			return false
		}
	}
	return true
}

func allMeasuredUT(measured []bool) bool {
	for _, ok := range measured {
		if !ok {
			return false
		}
	}
	return true
}

// bestTextUT is scoreTextUT of the lowest score.
func bestTextUT(results []reroute.Result) string {
	if len(results) == 0 {
		return "none"
	}
	best := results[0]
	for _, result := range results[1:] {
		if result.Score(reroute.DefaultLossPenalty) < best.Score(reroute.DefaultLossPenalty) {
			best = result
		}
	}
	return scoreTextUT(best)
}

func scoreTextUT(result reroute.Result) string {
	if !result.Usable() {
		return F.ToString("every one of ", result.Samples, " samples lost")
	}
	return F.ToString("score ", result.Score(reroute.DefaultLossPenalty), "ms (median ", result.Median, "ms, p90 ", result.P90, "ms, lost ", result.Failures, "/", result.Samples, ")")
}

// rerouteDialerUT dials through one client, as Outbound does.
type rerouteDialerUT struct {
	client rerouteClientUT
}

func (d rerouteDialerUT) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	switch N.NetworkName(network) {
	case N.NetworkTCP:
		return d.client.DialConn(ctx, destination)
	case N.NetworkUDP:
		conn, err := d.client.ListenPacket(ctx)
		if err != nil {
			return nil, err
		}
		return bufio.NewBindPacketConn(conn, destination), nil
	default:
		return nil, E.New("unsupported network: ", network)
	}
}

func (d rerouteDialerUT) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	return d.client.ListenPacket(ctx)
}

// CheckRoutesUT implements reroute.Checker; without ut_reroute no check runs.
func (h *Outbound) CheckRoutesUT(ctx context.Context, sampler reroute.Sampler, force bool) (reroute.Report, bool) {
	if h.ut == nil {
		return reroute.Report{}, false
	}
	return h.ut.CheckRoutesUT(ctx, sampler, force)
}
