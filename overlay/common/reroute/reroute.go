// Package reroute measures the route an outbound's connection takes against
// fresh ones, and says when to move.
//
// Routers spread flows over parallel links by a hash of their addresses and
// ports, so two sockets of one client to one server can cross different
// links, and those links are not alike: measured from one machine to one
// server at the same moment, source ports differed by 2 to 3 times in round
// trip. An outbound that keeps one connection (hysteria2 multiplexes every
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
	marginPercent      = 15
	defaultLossPenalty = 1000 // ms, as ut_quality's default loss_penalty
	sampleTimeout      = 5 * time.Second
)

// Result is one route's measurement: samples requests one after another.
type Result struct {
	Samples  int
	Failures int
	Median   uint16 // ms; 0 when every sample failed
	P90      uint16 // ms
	Score    uint32 // P90 + failure rate × loss penalty; math.MaxUint32 when every sample failed
}

// Usable is false when no sample got through.
func (r Result) Usable() bool {
	return r.Samples > 0 && r.Failures < r.Samples
}

// Sampler measures the route a dialer takes. ok is false when ctx ended
// first.
type Sampler func(ctx context.Context, dialer N.Dialer) (result Result, ok bool)

// NewSampler measures with samples URL tests of link (empty: urltest's
// default), one after another, after one request that is not counted: it
// carries the connection's handshake, which a fresh route pays and the route
// in use has already paid.
func NewSampler(link string, samples int, lossPenalty uint16) Sampler {
	if samples < 1 {
		samples = DefaultSamples
	}
	if lossPenalty == 0 {
		lossPenalty = defaultLossPenalty
	}
	return func(ctx context.Context, dialer N.Dialer) (Result, bool) {
		_, _ = sample(ctx, link, dialer)
		delays := make([]uint16, 0, samples)
		failures := 0
		for range samples {
			if ctx.Err() != nil {
				return Result{}, false
			}
			delay, err := sample(ctx, link, dialer)
			if err != nil {
				failures++
				continue
			}
			delays = append(delays, delay)
		}
		if ctx.Err() != nil {
			return Result{}, false
		}
		return resultOf(delays, failures, lossPenalty), true
	}
}

func sample(ctx context.Context, link string, dialer N.Dialer) (uint16, error) {
	sampleCtx, cancel := context.WithTimeout(ctx, sampleTimeout)
	defer cancel()
	type outcome struct {
		delay uint16
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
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

func resultOf(delays []uint16, failures int, lossPenalty uint16) Result {
	result := Result{
		Samples:  len(delays) + failures,
		Failures: failures,
		Score:    math.MaxUint32,
	}
	if len(delays) == 0 {
		return result
	}
	sorted := slices.Clone(delays)
	slices.Sort(sorted)
	result.Median = percentile(sorted, 50)
	result.P90 = percentile(sorted, 90)
	failureRate := float64(failures) / float64(result.Samples)
	result.Score = uint32(result.P90) + uint32(failureRate*float64(lossPenalty)+0.5)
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
	best := -1
	for i, candidate := range candidates {
		if !candidate.Usable() {
			continue
		}
		if best < 0 || candidate.Score < candidates[best].Score {
			best = i
		}
	}
	if best < 0 {
		return -1
	}
	if !current.Usable() {
		return best
	}
	need := uint64(margin)
	if relative := uint64(current.Score) * marginPercent / 100; relative > need {
		need = relative
	}
	if uint64(candidates[best].Score)+need < uint64(current.Score) {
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
