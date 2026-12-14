package group

import (
	"context"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/urltest"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	E "github.com/sagernet/sing/common/exceptions"
)

// Quality tests: a member is tested with several requests instead of one, and
// judged by the spread of their delays and by how many failed. A single URL
// test cannot see loss: QUIC and TCP turn a lost packet into a retransmission,
// so on a lossy path the first request may look fast while every tenth one
// takes a second more, or never returns.

const (
	defaultQualitySamplesUT     = 6
	defaultQualityLossPenaltyUT = 1000 // ms added to the score for a member whose every sample failed
	defaultQualityDegradeLossUT = 20   // percent of failed samples, two checks in a row
	MaxQualitySamplesUT         = 50
	qualitySampleTimeoutUT      = 5 * time.Second
)

// QualityUT is the result of one quality test of one member.
type QualityUT struct {
	Time     time.Time
	Samples  int
	Failures int
	Median   uint16 // ms; 0 when every sample failed
	P90      uint16 // ms
}

// FailureRate is the fraction of samples that failed, from 0 to 1.
func (q QualityUT) FailureRate() float64 {
	if q.Samples == 0 {
		return 1
	}
	return float64(q.Failures) / float64(q.Samples)
}

// Score is the 90th percentile delay plus the failure rate times
// lossPenalty, in ms; lower is better. Unusable (every sample failed) scores
// math.MaxUint32.
func (q QualityUT) Score(lossPenalty uint16) uint32 {
	if q.Samples == 0 || q.Failures >= q.Samples {
		return math.MaxUint32
	}
	return uint32(q.P90) + uint32(q.FailureRate()*float64(lossPenalty)+0.5)
}

type urlTestQualityUT struct {
	samples     int
	lossPenalty uint16
	degradeLoss uint8
}

func newURLTestQualityUT(options *option.UTQualityOptions) (*urlTestQualityUT, error) {
	if options == nil {
		return nil, nil
	}
	quality := &urlTestQualityUT{
		samples:     options.Samples,
		lossPenalty: options.LossPenalty,
		degradeLoss: options.DegradeLoss,
	}
	if quality.samples == 0 {
		quality.samples = defaultQualitySamplesUT
	}
	if quality.samples < 1 || quality.samples > MaxQualitySamplesUT {
		return nil, E.New("ut_quality: samples must be from 1 to ", MaxQualitySamplesUT)
	}
	if quality.lossPenalty == 0 {
		quality.lossPenalty = defaultQualityLossPenaltyUT
	}
	if quality.degradeLoss == 0 {
		quality.degradeLoss = defaultQualityDegradeLossUT
	}
	if quality.degradeLoss > 100 {
		return nil, E.New("ut_quality: degrade_loss is a percentage, from 1 to 100")
	}
	return quality, nil
}

// unusable: every sample of the last test failed, or more than degradeLoss
// percent failed in each of the last two tests.
func (q *urlTestQualityUT) unusable(record qualityRecordUT) bool {
	if record.last.Failures >= record.last.Samples {
		return true
	}
	threshold := float64(q.degradeLoss) / 100
	return record.hasPrevious && record.last.FailureRate() > threshold && record.previous.FailureRate() > threshold
}

type qualityRecordUT struct {
	last        QualityUT
	previous    QualityUT
	hasPrevious bool
}

// The results are kept by tag for the life of the process, like the dashboard
// keeps them on screen: a restarted service retests its groups at once, and a
// stale record only matters until then.
var qualityStoreUT = struct {
	access  sync.RWMutex
	records map[string]qualityRecordUT
}{records: make(map[string]qualityRecordUT)}

func loadQualityRecordUT(tag string) (qualityRecordUT, bool) {
	qualityStoreUT.access.RLock()
	defer qualityStoreUT.access.RUnlock()
	record, loaded := qualityStoreUT.records[tag]
	return record, loaded
}

// LoadQualityUT returns the last quality test of tag, and whether the two
// tests before were both over the default degrade_loss.
func LoadQualityUT(tag string) (quality QualityUT, degraded bool, loaded bool) {
	record, loaded := loadQualityRecordUT(tag)
	if !loaded {
		return QualityUT{}, false, false
	}
	defaults := urlTestQualityUT{degradeLoss: defaultQualityDegradeLossUT}
	return record.last, defaults.unusable(record), true
}

func storeQualityRecordUT(tag string, quality QualityUT) {
	qualityStoreUT.access.Lock()
	defer qualityStoreUT.access.Unlock()
	record, loaded := qualityStoreUT.records[tag]
	if loaded {
		record.previous = record.last
		record.hasPrevious = true
	}
	record.last = quality
	qualityStoreUT.records[tag] = record
}

// qualityTestUT runs samples URL tests one after another. ok is false when
// ctx ended first: a partial test is not stored.
func qualityTestUT(ctx context.Context, link string, detour adapter.Outbound, samples int) (quality QualityUT, ok bool) {
	delays := make([]uint16, 0, samples)
	failures := 0
	for range samples {
		if ctx.Err() != nil {
			return QualityUT{}, false
		}
		delay, err := urlTestSampleUT(ctx, link, detour)
		if err != nil {
			failures++
			continue
		}
		delays = append(delays, delay)
	}
	if ctx.Err() != nil {
		return QualityUT{}, false
	}
	return qualityOfUT(delays, failures), true
}

func urlTestSampleUT(ctx context.Context, link string, detour adapter.Outbound) (uint16, error) {
	sampleCtx, cancel := context.WithTimeout(ctx, qualitySampleTimeoutUT)
	defer cancel()
	testChan := make(chan urlTestResult, 1)
	go func() {
		delay, err := urltest.URLTest(sampleCtx, link, detour)
		testChan <- urlTestResult{delay, err}
	}()
	select {
	case result := <-testChan:
		return result.delay, result.err
	case <-sampleCtx.Done():
		return 0, sampleCtx.Err()
	}
}

func qualityOfUT(delays []uint16, failures int) QualityUT {
	quality := QualityUT{
		Time:     time.Now(),
		Samples:  len(delays) + failures,
		Failures: failures,
	}
	if len(delays) == 0 {
		return quality
	}
	sorted := slices.Clone(delays)
	slices.Sort(sorted)
	quality.Median = percentileUT(sorted, 50)
	quality.P90 = percentileUT(sorted, 90)
	return quality
}

// percentileUT is the nearest-rank percentile of sorted, which is not empty.
func percentileUT(sorted []uint16, percent int) uint16 {
	rank := (percent*len(sorted) + 99) / 100
	if rank < 1 {
		rank = 1
	}
	return sorted[rank-1]
}

// storeQualityUT keeps the result and puts its median in the delay history,
// which the dashboard, the clash API and groups without ut_quality read; a
// member whose every sample failed loses its history, as after a failed URL
// test.
func storeQualityUT(history *urltest.HistoryStorage, logger log.Logger, tag string, quality QualityUT) {
	storeQualityRecordUT(tag, quality)
	if quality.Failures >= quality.Samples {
		logger.Debug("outbound ", tag, " unavailable: ", quality.Samples, " of ", quality.Samples, " quality samples failed")
		history.DeleteURLTestHistory(tag)
		return
	}
	logger.Debug("outbound ", tag, " quality: median ", quality.Median, "ms, p90 ", quality.P90, "ms, ", quality.Failures, " of ", quality.Samples, " failed")
	history.StoreURLTestHistory(tag, &adapter.URLTestHistory{
		Time:  quality.Time,
		Delay: quality.Median,
	})
}

// scoreUT is a member's score for selection, false when it is not to be
// used: degraded, or never tested. A member tested only with a plain URL test
// scores its delay.
func (g *URLTestGroup) scoreUT(tag string) (uint32, bool) {
	if tag == "" {
		return 0, false
	}
	if record, loaded := loadQualityRecordUT(tag); loaded {
		if g.ut.unusable(record) {
			return 0, false
		}
		return record.last.Score(g.ut.lossPenalty), true
	}
	if history := g.history.LoadURLTestHistory(tag); history != nil {
		return uint32(history.Delay), true
	}
	return 0, false
}
