package group

import (
	"context"
	"sync"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/reroute"
	"github.com/sagernet/sing-box/common/urltest"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common"
	"github.com/sagernet/sing/common/batch"
	N "github.com/sagernet/sing/common/network"
)

// The dashboard's URL tests (daemon URLTest) store each member's result as
// soon as it is known. Upstream's urlTestOutbounds stores a whole batch after
// its slowest member, so a group showed nothing until every member had
// answered or hit C.TCPTimeout. Timed and background checks keep upstream's
// code, except in groups with ut_quality.

const urlTestConcurrencyUT = 10 // as urlTestOutbounds

// URLTestUT runs the daemon's URLTest for outbound: a urltest or ut_balance
// group with its own url (and its own ut_quality when samples is 0), any
// other group member by member with link, a single outbound with link.
// samples > 0 makes every member's test a quality test of that many samples.
// It returns at once; results arrive through the history storage. Always
// true, so that the call site in daemon/started_service.go can return.
func URLTestUT(ctx context.Context, outboundManager adapter.OutboundManager, history *urltest.HistoryStorage, logger log.Logger, outbound adapter.Outbound, link string, samples int) bool {
	switch outbound := outbound.(type) {
	case *URLTest:
		go outbound.group.urlTestUT(outbound.ctx, samples)
	case *BalanceUT:
		go outbound.group.urlTestUT(outbound.ctx, samples)
	case adapter.OutboundGroup:
		members := common.FilterNotNil(common.Map(outbound.All(), func(it string) adapter.Outbound {
			member, _ := outboundManager.Outbound(it)
			return member
		}))
		go urlTestMembersUT(ctx, outboundManager, history, logger, members, link, samples)
	default:
		go func() {
			tester := newURLTestStreamUT(ctx, outboundManager, history, logger, samples)
			tester.urgent = true
			tester.testOne(outbound.Tag(), outbound, link)
		}()
	}
	return true
}

// URLTestOutboundsUT tests outbounds member by member with link, storing as
// it goes, and returns when all are done.
func URLTestOutboundsUT(ctx context.Context, outboundManager adapter.OutboundManager, history *urltest.HistoryStorage, logger log.Logger, outbounds []adapter.Outbound, link string) {
	urlTestMembersUT(ctx, outboundManager, history, logger, outbounds, link, 0)
}

func urlTestMembersUT(ctx context.Context, outboundManager adapter.OutboundManager, history *urltest.HistoryStorage, logger log.Logger, outbounds []adapter.Outbound, link string, samples int) {
	tester := newURLTestStreamUT(ctx, outboundManager, history, logger, samples)
	tester.urgent = true
	tester.test(outbounds, link)
	tester.batch.Wait()
	history.NotifyUpdated()
}

func (s *URLTest) initUT(options *option.UTQualityOptions) error {
	quality, err := newURLTestQualityUT(options)
	s.ut = quality
	return err
}

// urlTestUT tests every member now, storing as it goes. samples 0 means the
// group's own ut_quality, if any.
func (g *URLTestGroup) urlTestUT(ctx context.Context, samples int) {
	if g.checking.Swap(true) {
		return
	}
	defer g.checking.Store(false)
	if samples == 0 && g.ut != nil {
		samples = g.ut.samples
	}
	tester := newURLTestStreamUT(ctx, g.outbound, g.history, g.logger, samples)
	tester.urgent = true
	tester.test(g.outbounds, g.link)
	tester.batch.Wait()
	g.performUpdateCheck()
	g.history.NotifyUpdated()
}

// qualityCheckUT is urlTest for a group with ut_quality: the timed and
// background checks. Without force, a member tested within the interval is
// skipped, as upstream skips one with a recent delay.
func (g *URLTestGroup) qualityCheckUT(ctx context.Context, force bool) map[string]uint16 {
	tester := newURLTestStreamUT(ctx, g.outbound, g.history, g.logger, g.ut.samples)
	if !force {
		tester.fresh = g.interval
	}
	tester.test(g.outbounds, g.link)
	tester.batch.Wait()
	g.performUpdateCheck()
	g.history.NotifyUpdated()
	return tester.results()
}

// selectUT is Select for a group with ut_quality: the member with the lowest
// score (90th percentile delay plus a penalty for failed samples), keeping
// the current one unless another beats it by more than the tolerance.
// Degraded members are left out.
func (g *URLTestGroup) selectUT(network string) (adapter.Outbound, bool) {
	var selected adapter.Outbound
	switch network {
	case N.NetworkTCP:
		selected = g.selectedOutboundTCP.Load()
	case N.NetworkUDP:
		selected = g.selectedOutboundUDP.Load()
	}
	var (
		best           adapter.Outbound
		bestScore      uint32
		selectedScore  uint32
		selectedUsable bool
	)
	for _, detour := range g.outbounds {
		if !common.Contains(detour.Network(), network) {
			continue
		}
		score, usable := g.scoreUT(RealTag(detour, network))
		if !usable {
			continue
		}
		if detour == selected {
			selectedScore = score
			selectedUsable = true
		}
		if best == nil || score < bestScore {
			best = detour
			bestScore = score
		}
	}
	if best == nil {
		for _, detour := range g.outbounds {
			if common.Contains(detour.Network(), network) {
				return detour, false
			}
		}
		return nil, false
	}
	if selectedUsable && uint64(bestScore)+uint64(g.tolerance) >= uint64(selectedScore) {
		return selected, true
	}
	return best, true
}

type urlTestStreamUT struct {
	ctx      context.Context
	outbound adapter.OutboundManager
	history  *urltest.HistoryStorage
	logger   log.Logger
	batch    *batch.Batch[any]
	samples  int             // > 0: quality tests
	fresh    time.Duration   // > 0: skip members tested within it
	urgent   bool            // the dashboard asked: route checks run at once
	checked  map[string]bool // only test touches it, on the caller's goroutine
	access   sync.Mutex
	result   map[string]uint16
}

func newURLTestStreamUT(ctx context.Context, outboundManager adapter.OutboundManager, history *urltest.HistoryStorage, logger log.Logger, samples int) *urlTestStreamUT {
	b, _ := batch.New(ctx, batch.WithConcurrencyNum[any](urlTestConcurrencyUT))
	return &urlTestStreamUT{
		ctx:      ctx,
		outbound: outboundManager,
		history:  history,
		logger:   logger,
		batch:    b,
		samples:  samples,
		checked:  make(map[string]bool),
		result:   make(map[string]uint16),
	}
}

func (t *urlTestStreamUT) results() map[string]uint16 {
	t.access.Lock()
	defer t.access.Unlock()
	return t.result
}

func (t *urlTestStreamUT) test(outbounds []adapter.Outbound, link string) {
	for _, detour := range outbounds {
		tag := detour.Tag()
		if t.checked[tag] {
			continue
		}
		t.checked[tag] = true
		switch nested := detour.(type) {
		case *URLTest:
			t.batch.Go(tag, func() (any, error) {
				t.testGroup(nested.group)
				return nil, nil
			})
		case *BalanceUT:
			t.batch.Go(tag, func() (any, error) {
				t.testGroup(nested.group)
				return nil, nil
			})
		case adapter.OutboundGroup:
			t.test(common.FilterNotNil(common.Map(nested.All(), func(it string) adapter.Outbound {
				member, _ := t.outbound.Outbound(it)
				return member
			})), link)
		default:
			if t.fresh > 0 && t.testedWithin(tag) {
				continue
			}
			t.batch.Go(tag, func() (any, error) {
				t.testOne(tag, detour, link)
				return nil, nil
			})
		}
	}
}

// testGroup tests a nested urltest or ut_balance group with its own url and
// settings: the dashboard's samples, or else the group's own ut_quality.
func (t *urlTestStreamUT) testGroup(group *URLTestGroup) {
	if t.fresh > 0 {
		group.CheckOutbounds(t.ctx, false)
		return
	}
	group.urlTestUT(t.ctx, t.samples)
}

func (t *urlTestStreamUT) testedWithin(tag string) bool {
	if t.samples > 0 {
		record, loaded := loadQualityRecordUT(tag)
		return loaded && time.Since(record.last.Time) < t.fresh
	}
	history := t.history.LoadURLTestHistory(tag)
	return history != nil && time.Since(history.Time) < t.fresh
}

func (t *urlTestStreamUT) testOne(tag string, detour adapter.Outbound, link string) {
	if t.samples > 0 {
		if t.testQuality(tag, detour, link) {
			t.checkRoute(tag, detour, link)
		}
		return
	}
	testCtx, cancel := context.WithTimeout(t.ctx, C.TCPTimeout)
	defer cancel()
	testChan := make(chan urlTestResult, 1)
	go func() {
		delay, testErr := urltest.URLTest(testCtx, link, detour)
		testChan <- urlTestResult{delay, testErr}
	}()
	var result urlTestResult
	select {
	case result = <-testChan:
	case <-testCtx.Done():
		result.err = testCtx.Err()
	}
	if t.ctx.Err() != nil {
		return
	}
	if result.err != nil {
		t.logger.Debug("outbound ", tag, " unavailable: ", result.err)
		t.history.DeleteURLTestHistory(tag)
		return
	}
	t.logger.Debug("outbound ", tag, " available: ", result.delay, "ms")
	t.history.StoreURLTestHistory(tag, &adapter.URLTestHistory{
		Time:  time.Now(),
		Delay: result.delay,
	})
	t.access.Lock()
	t.result[tag] = result.delay
	t.access.Unlock()
}

// testQuality runs and stores a member's quality test; false when it was cut
// short.
func (t *urlTestStreamUT) testQuality(tag string, detour adapter.Outbound, link string) bool {
	quality, ok := qualityTestUT(t.ctx, link, detour, t.samples)
	if !ok {
		return false
	}
	storeQualityUT(t.history, t.logger, tag, quality)
	if quality.Usable() {
		t.access.Lock()
		t.result[tag] = quality.Median
		t.access.Unlock()
	}
	return true
}

// checkRoute checks the route of an outbound that keeps one connection
// (common/reroute): at once for the dashboard's test, under the outbound's
// own conditions for a group's checks. When new connections move to
// another route, the node's quality is that route's, measured by the check.
func (t *urlTestStreamUT) checkRoute(tag string, detour adapter.Outbound, link string) {
	checker, isChecker := detour.(reroute.Checker)
	if !isChecker {
		return
	}
	report, checked := checker.CheckRoutesUT(t.ctx, reroute.NewSampler(link, t.samples), t.urgent)
	if !checked || t.ctx.Err() != nil {
		return
	}
	if report.Chosen < 0 {
		// The report arrives seconds after the node's quality, which
		// already notified: tell the dashboard again.
		t.history.NotifyUpdated()
		return
	}
	// The route moved: the node's quality was measured on the old one.
	// Probes measure packets, not requests, so measure the new route the
	// way the node was measured.
	t.testQuality(tag, detour, link)
}
