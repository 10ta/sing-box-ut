package group

import (
	"context"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/urltest"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing/common"
	"github.com/sagernet/sing/common/batch"
)

// The dashboard's URL tests (daemon URLTest) store each member's result as
// soon as it is known. Upstream's urlTestOutbounds stores a whole batch after
// its slowest member, so a group showed nothing until every member had
// answered or hit C.TCPTimeout. Timed and background checks keep upstream's
// code.

const urlTestConcurrencyUT = 10 // as urlTestOutbounds

// URLTestOutboundsUT is URLTestOutbounds without the result map, storing as it
// goes. Nested urltest groups test with their own url, nested selectors are
// walked with link (as upstream).
func URLTestOutboundsUT(ctx context.Context, outboundManager adapter.OutboundManager, history *urltest.HistoryStorage, logger log.Logger, outbounds []adapter.Outbound, link string) {
	tester := newURLTestStreamUT(ctx, outboundManager, history, logger)
	tester.test(outbounds, link)
	tester.batch.Wait()
	history.NotifyUpdated()
}

// CheckOutboundsUT is CheckOutbounds(true) storing as it goes.
func (s *URLTest) CheckOutboundsUT() {
	s.group.urlTestUT(s.ctx)
}

func (g *URLTestGroup) urlTestUT(ctx context.Context) {
	if g.checking.Swap(true) {
		return
	}
	defer g.checking.Store(false)
	tester := newURLTestStreamUT(ctx, g.outbound, g.history, g.logger)
	tester.test(g.outbounds, g.link)
	tester.batch.Wait()
	g.performUpdateCheck()
	g.history.NotifyUpdated()
}

type urlTestStreamUT struct {
	ctx      context.Context
	outbound adapter.OutboundManager
	history  *urltest.HistoryStorage
	logger   log.Logger
	batch    *batch.Batch[any]
	checked  map[string]bool // only test touches it, on the caller's goroutine
}

func newURLTestStreamUT(ctx context.Context, outboundManager adapter.OutboundManager, history *urltest.HistoryStorage, logger log.Logger) *urlTestStreamUT {
	b, _ := batch.New(ctx, batch.WithConcurrencyNum[any](urlTestConcurrencyUT))
	return &urlTestStreamUT{
		ctx:      ctx,
		outbound: outboundManager,
		history:  history,
		logger:   logger,
		batch:    b,
		checked:  make(map[string]bool),
	}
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
				nested.group.urlTestUT(t.ctx)
				return nil, nil
			})
		case adapter.OutboundGroup:
			t.test(common.FilterNotNil(common.Map(nested.All(), func(it string) adapter.Outbound {
				member, _ := t.outbound.Outbound(it)
				return member
			})), link)
		default:
			t.batch.Go(tag, func() (any, error) {
				t.testOne(tag, detour, link)
				return nil, nil
			})
		}
	}
}

func (t *urlTestStreamUT) testOne(tag string, detour adapter.Outbound, link string) {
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
}
