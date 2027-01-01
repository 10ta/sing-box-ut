// Package reroute measures the route an outbound's connection takes against
// fresh ones, and says when to move.
//
// Where a network has several links side by side (ECMP), the addresses and
// ports of a flow decide which of them it takes. So the source port matters:
// from one machine to one server at the same moment, some ports had 2 to 3
// times the round trip of others. An outbound that keeps one connection (hysteria2 multiplexes every
// proxied connection over one QUIC connection) keeps whatever route its
// socket drew until the connection closes. A check opens fresh connections,
// on new sockets and so on routes of their own, measures them and the one in
// use the same way, and moves new connections to a clearly better one; the
// old connection is left to its streams and closes once it is idle.
//
// The idea is tsubasa's (several sockets are several routes, measure them,
// keep to the best with a margin); tsubasa does it per packet inside one
// session of its own protocol, this does it per connection, which is what a
// client of an unchanged server can do.
package reroute

import (
	"context"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/urltest"
	"github.com/sagernet/sing/common"
	N "github.com/sagernet/sing/common/network"
)

const (
	DefaultCandidates = 2
	MaxCandidates     = 4
	DefaultSamples    = 6
	MaxSamples        = 50
	DefaultInterval   = 10 * time.Minute
	MinInterval       = time.Minute
	DefaultMargin     = 30 // ms

	// A candidate must also beat the route in use by this share of its score.
	marginPercent = 15
	sampleTimeout = 5 * time.Second

	// DefaultLossPenalty is what a route check adds to the score of a route
	// whose every sample failed, in ms; also ut_quality's default loss_penalty.
	DefaultLossPenalty = 1000
)

// Result is one measurement: samples requests one after another. Route checks
// and the groups' quality tests (protocol/group/quality_ut.go) share it.
type Result struct {
	Samples  int
	Failures int
	Median   uint16 // ms; 0 when every sample failed
	P90      uint16 // ms
}

// Usable is false when no sample got through.
func (r Result) Usable() bool {
	return r.Samples > 0 && r.Failures < r.Samples
}

// FailureRate is the fraction of samples that failed, from 0 to 1.
func (r Result) FailureRate() float64 {
	if r.Samples == 0 {
		return 1
	}
	return float64(r.Failures) / float64(r.Samples)
}

// Score is the 90th percentile delay plus the failure rate times lossPenalty,
// in ms; lower is better. A result that is not usable scores math.MaxUint32.
func (r Result) Score(lossPenalty uint16) uint32 {
	if !r.Usable() {
		return math.MaxUint32
	}
	return uint32(r.P90) + uint32(r.FailureRate()*float64(lossPenalty)+0.5)
}

// Sampler measures the route a dialer takes. ok is false when ctx ended
// first.
type Sampler func(ctx context.Context, dialer N.Dialer) (result Result, ok bool)

// NewSampler measures with samples URL tests of link (empty: urltest's
// default), one after another, after one request that is not counted: it
// carries the connection's handshake, which a fresh route pays and the route
// in use has already paid.
func NewSampler(link string, samples int) Sampler {
	if samples < 1 {
		samples = DefaultSamples
	}
	return func(ctx context.Context, dialer N.Dialer) (Result, bool) {
		var running sync.WaitGroup
		_, _ = sample(ctx, link, dialer, &running)
		// The check has told its clients whether to keep their connections.
		return measure(ctx, samples, func(bool) (uint16, error) { return sample(ctx, link, dialer, &running) })
	}
}

// Measure runs samples URL tests of link one after another. ok is false when
// ctx ended first: a partial measurement says nothing.
//
// All samples share the outbound's connection, and the last one lets go of it.
// Otherwise an outbound no route uses would open one for each of them, from
// several source ports with hachimi, and a NAT with few ports to give takes
// them from connections in use.
func Measure(ctx context.Context, link string, dialer N.Dialer, samples int) (result Result, ok bool) {
	var (
		keepCtx  = urltest.ContextWithKeepSessionUT(ctx)
		released bool
		running  sync.WaitGroup
	)
	result, ok = measure(ctx, samples, func(last bool) (uint16, error) {
		sampleCtx := keepCtx
		if last {
			sampleCtx = ctx
		}
		delay, err := sample(sampleCtx, link, dialer, &running)
		released = last && err == nil
		return delay, err
	})
	if keeper, isKeeper := common.Cast[adapter.IdleConnectionKeeper](dialer); isKeeper && !released {
		// Cut short, or the last sample did not get as far as letting go.
		go func() {
			running.Wait()
			keeper.CloseIdleConnections()
		}()
	}
	return result, ok
}

func measure(ctx context.Context, samples int, sample func(last bool) (uint16, error)) (result Result, ok bool) {
	delays := make([]uint16, 0, samples)
	failures := 0
	for i := range samples {
		if ctx.Err() != nil {
			return Result{}, false
		}
		delay, err := sample(i == samples-1)
		if err != nil {
			failures++
			continue
		}
		delays = append(delays, delay)
	}
	if ctx.Err() != nil {
		return Result{}, false
	}
	return ResultOf(delays, failures), true
}

// sample is one URL test. It returns when its time is up; running ends when
// the test has.
func sample(ctx context.Context, link string, dialer N.Dialer, running *sync.WaitGroup) (uint16, error) {
	sampleCtx, cancel := context.WithTimeout(ctx, sampleTimeout)
	defer cancel()
	type outcome struct {
		delay uint16
		err   error
	}
	done := make(chan outcome, 1)
	running.Add(1)
	go func() {
		defer running.Done()
		delay, err := urltest.URLTest(sampleCtx, link, dialer)
		done <- outcome{delay, err}
	}()
	select {
	case result := <-done:
		return result.delay, result.err
	case <-sampleCtx.Done():
		return 0, sampleCtx.Err()
	}
}

// ResultOf is the result of a measurement with these delays and failures.
func ResultOf(delays []uint16, failures int) Result {
	result := Result{
		Samples:  len(delays) + failures,
		Failures: failures,
	}
	if len(delays) == 0 {
		return result
	}
	sorted := slices.Clone(delays)
	slices.Sort(sorted)
	result.Median = percentile(sorted, 50)
	result.P90 = percentile(sorted, 90)
	return result
}

// percentile is the nearest-rank percentile of sorted, which is not empty.
func percentile(sorted []uint16, percent int) uint16 {
	rank := (percent*len(sorted) + 99) / 100
	if rank < 1 {
		rank = 1
	}
	return sorted[rank-1]
}

// Choose is the index of the candidate to move to, or -1 to stay: the best
// usable candidate, when it beats the route in use by margin ms and by
// marginPercent of its score, or whenever the route in use is not usable.
func Choose(current Result, candidates []Result, margin uint16) int {
	best, bestScore := -1, uint32(0)
	for i, candidate := range candidates {
		if !candidate.Usable() {
			continue
		}
		if score := candidate.Score(DefaultLossPenalty); best < 0 || score < bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return -1
	}
	if !current.Usable() {
		return best
	}
	need, score := uint64(margin), uint64(current.Score(DefaultLossPenalty))
	if relative := score * marginPercent / 100; relative > need {
		need = relative
	}
	if uint64(bestScore)+need < score {
		return best
	}
	return -1
}

// Report is a check's outcome.
type Report struct {
	Time       time.Time
	Current    Result
	Candidates []Result
	Chosen     int // index into Candidates; -1: the route in use was kept
	Switches   int // moves since the outbound started
}

// Checker is an outbound that can check its route. force skips the
// conditions of a timed check (used since the last one, interval passed);
// ok is false when no check ran.
type Checker interface {
	CheckRoutesUT(ctx context.Context, sampler Sampler, force bool) (report Report, ok bool)
}

var reports = struct {
	access sync.RWMutex
	byTag  map[string]Report
}{byTag: make(map[string]Report)}

// Store keeps tag's last report for the dashboard.
func Store(tag string, report Report) {
	reports.access.Lock()
	defer reports.access.Unlock()
	reports.byTag[tag] = report
}

// Load returns tag's last report.
func Load(tag string) (Report, bool) {
	reports.access.RLock()
	defer reports.access.RUnlock()
	report, loaded := reports.byTag[tag]
	return report, loaded
}

// FromConnection is true for a dial made for a proxied connection, false for
// one made by a URL or quality test, which carries no inbound.
func FromConnection(ctx context.Context) bool {
	metadata := adapter.ContextFrom(ctx)
	return metadata != nil && metadata.Inbound != ""
}
