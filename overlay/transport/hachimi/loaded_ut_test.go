package hachimi

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	M "github.com/sagernet/sing/common/metadata"
)

// Small requests while downloads fill the link: FEC on both ends and path
// selection, as configured in practice. A request begins when it is due, also
// if the ones before have no answer yet. HACHIMI_METER=1, without -race;
// HACHIMI_RECONNECT picks a link, HACHIMI_LOADED_ROUNDS the runs per row (3).

var (
	loadedLinks = []reconnectLink{
		{"50-cap", 50, 50 * time.Millisecond, 0, 50, reconnectRoom},
		{"50-nocap", 50, 50 * time.Millisecond, 0, 1000, reconnectRoom},
		{"50-loss13-cap", 50, 50 * time.Millisecond, 0.13, 50, reconnectRoom},
		{"50-loss13-nocap", 50, 50 * time.Millisecond, 0.13, 1000, reconnectRoom},
		{"5-deep", 5, 50 * time.Millisecond, 0, 1000, 300 * time.Millisecond},
		{"50-police", 50, 50 * time.Millisecond, 0, 1000, 5 * time.Millisecond},
		{"50-onset13", 50, 50 * time.Millisecond, 0, 1000, reconnectRoom},
		{"50-onset30", 50, 50 * time.Millisecond, 0, 1000, reconnectRoom},
		// 25 kB of queue. 5 ms at 5 Mbit/s are two packets: any burst is lost.
		{"8-police-loss20", 8, 50 * time.Millisecond, 0.2, 1000, 25 * time.Millisecond},
		{"5-police-25k", 5, 50 * time.Millisecond, 0, 1000, 40 * time.Millisecond},
		{"2-police", 2, 50 * time.Millisecond, 0, 1000, 100 * time.Millisecond},
		{"80-loss16", 80, 75 * time.Millisecond, 0.16, 200, reconnectRoom},
		{"5-police", 5, 50 * time.Millisecond, 0, 1000, 5 * time.Millisecond},
	}
	// Random loss that begins when the measurement does.
	loadedOnset = map[string]float64{"50-onset13": 0.13, "50-onset30": 0.3}
	loadedWays  = []struct {
		name    string
		options congestion.Options
	}{
		{"now", congestion.Options{StreamStartup: true, Tuning: congestion.Tuning{StartupGain: 2.885, StartupCwndGain: 2.885, Resume: true}}},
		{"cap", congestion.Options{StreamStartup: true, Tuning: congestion.Tuning{StartupGain: 2.885, StartupCwndGain: 2.885, Resume: true, SelfCap: true, SelfCapSure: 0.9}}},
	}
)

const (
	loadedPage  = 30 << 10
	loadedEvery = 100 * time.Millisecond
	loadedTime  = 10 * time.Second
)

// loadedFlow is a download that goes on until it is stopped.
type loadedFlow struct {
	conn  io.Closer
	bytes atomic.Int64
	pause atomic.Int64 // the longest without a byte, while measured
}

type loadedRow struct {
	tiny, page     []time.Duration
	failed, late   int // no answer; begun with five others under way
	bulk, slowest  float64
	pause, deepest time.Duration
	full           uint64
	repairs, down  uint64
}

func (b *reconnectBench) loaded(flows int, row *loadedRow) error {
	b.watch.Store(nil)
	client, main := b.open(b.t, b.ctx)
	defer client.CloseWithError(io.EOF)
	var measuring atomic.Bool
	size := b.link.mbps * 1e6 / 8 * (loadedTime.Seconds() + 15)
	if flows > 1 {
		size *= 2 / float64(flows) // one may get twice its share
	}
	var downloads []*loadedFlow
	for range flows {
		c, err := client.DialConn(b.ctx, M.ParseSocksaddr("size.test:80"))
		if err != nil {
			return err
		}
		flow := &loadedFlow{conn: c}
		defer c.Close()
		if _, err = c.Write(binary.BigEndian.AppendUint32(nil, uint32(size))); err != nil {
			return err
		}
		downloads = append(downloads, flow)
		go func() {
			buffer := make([]byte, 32<<10)
			last := time.Now()
			for {
				n, err := c.Read(buffer)
				now := time.Now()
				if measuring.Load() {
					flow.bytes.Add(int64(n))
					flow.pause.Store(max(flow.pause.Load(), int64(now.Sub(last))))
				}
				last = now
				if err != nil {
					return
				}
			}
		}()
	}
	time.Sleep(3 * time.Second) // startup is over
	if loss := loadedOnset[b.link.name]; loss > 0 {
		b.shape(loss)
		defer b.shape(b.link.loss)
	}
	before, _ := b.relay.books(main)
	b.relay.watch(false)
	measuring.Store(true)
	start := time.Now()
	var access sync.Mutex
	var requests sync.WaitGroup
	underWay := 0
	for i := range int(loadedTime / loadedEvery) {
		due := start.Add(time.Duration(i) * loadedEvery)
		time.Sleep(time.Until(due))
		size := 1
		if i%2 == 1 {
			size = loadedPage
		}
		access.Lock()
		if underWay++; underWay > 5 {
			row.late++
		}
		access.Unlock()
		requests.Add(1)
		go func() {
			defer requests.Done()
			ctx, cancel := context.WithTimeout(b.ctx, 10*time.Second)
			defer cancel()
			_, err := fecDownload(ctx, client, size)
			elapsed := time.Since(due)
			access.Lock()
			defer access.Unlock()
			underWay--
			switch {
			case err != nil || elapsed > 10*time.Second:
				row.failed++
			case size == 1:
				row.tiny = append(row.tiny, elapsed)
			default:
				row.page = append(row.page, elapsed)
			}
		}()
	}
	requests.Wait()
	elapsed := time.Since(start).Seconds()
	measuring.Store(false)
	after, _ := b.relay.books(main)
	_, full, deepest := b.relay.watch(false)
	slowest := 0.0
	for i, flow := range downloads {
		rate := float64(flow.bytes.Load()) * 8e-6 / elapsed
		row.bulk += rate
		if i == 0 || rate < slowest {
			slowest = rate
		}
		row.pause = max(row.pause, time.Duration(flow.pause.Load()))
	}
	row.slowest += slowest
	row.full += full
	row.deepest = max(row.deepest, deepest)
	sum := after.since(before).down
	row.repairs += sum.in[2]
	row.down += sum.ip()
	return nil
}

func TestLoadedPages(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 to measure requests during downloads")
	}
	only := os.Getenv("HACHIMI_RECONNECT")
	for _, link := range loadedLinks {
		if only == "" || only == link.name {
			t.Run(link.name, func(t *testing.T) { testLoadedPages(t, link) })
		}
	}
}

// watchCap notes what every count did to the cap.
func watchCap(on bool) func() string {
	if !on {
		return func() string { return "" }
	}
	var access sync.Mutex
	var line strings.Builder
	start := time.Now()
	note := func(now time.Time, rate, loss, own, limit float64, testing bool) {
		access.Lock()
		defer access.Unlock()
		mark := ""
		if testing {
			mark = "?"
		}
		if line.Len() < 20000 {
			fmt.Fprintf(&line, " %.1f:%.1f,%.0f,%.0f,%.1f%s", now.Sub(start).Seconds(), rate*8e-6, 100*loss, 100*own, limit*8e-6, mark)
		}
	}
	congestion.SelfCapWatch.Store(&note)
	return func() string {
		congestion.SelfCapWatch.Store(nil)
		access.Lock()
		defer access.Unlock()
		return line.String()
	}
}

func testLoadedPages(t *testing.T, link reconnectLink) {
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Minute)
	defer cancel()
	var benches []*reconnectBench
	for _, way := range loadedWays {
		sender := way.options
		benches = append(benches, newReconnectBench(t, ctx, link, sender))
	}
	rounds := 3
	if _, err := fmt.Sscan(os.Getenv("HACHIMI_LOADED_ROUNDS"), &rounds); err != nil || rounds < 1 {
		rounds = 3
	}
	for _, flows := range []int{1, 8} {
		rows := make([]loadedRow, len(benches))
		for round := range rounds {
			for k := range benches {
				i := (k + round) % len(benches) // who goes first changes
				told := watchCap(loadedWays[i].options.Tuning.SelfCap && round == 0)
				if err := benches[i].loaded(flows, &rows[i]); err != nil {
					t.Errorf("%s: %v", loadedWays[i].name, err)
				}
				if line := told(); line != "" {
					t.Logf("%s: %d flows, cap in round %d, seconds:sent,lost,own,cap in Mbit/s and %%, ? on trial:%s", loadedWays[i].name, flows, round, line)
				}
			}
		}
		for i, way := range loadedWays {
			r, n := &rows[i], float64(rounds)
			if len(r.tiny) == 0 || len(r.page) == 0 {
				t.Errorf("%s: no answers", way.name)
				continue
			}
			ranks := func(values []time.Duration) string {
				return fmt.Sprintf("%v/%v/%v", ledgerRank(values, 50), ledgerRank(values, 95), slices.Max(values).Round(time.Millisecond))
			}
			t.Logf("%d flows, %s: 1 B %s, 30 KiB %s (p50/p95/most of %d, %d); failed %d, crowded %d; bulk %.1f Mbit/s, slowest flow %.2f, longest pause %v; queue up to %v, drops %.1f%%, repairs %.1f%% of the wire",
				flows, way.name, ranks(r.tiny), ranks(r.page), len(r.tiny), len(r.page), r.failed, r.late, r.bulk/n, r.slowest/n, r.pause.Round(time.Millisecond),
				r.deepest.Round(time.Millisecond), 100*float64(r.full)*1400/float64(max(r.down, 1)), 100*float64(r.repairs)/float64(max(r.down, 1)))
			if r.failed > 0 {
				t.Errorf("%s: %d requests failed", way.name, r.failed)
			}
		}
	}
}
