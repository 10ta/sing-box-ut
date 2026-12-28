package hachimi

import (
	"math"
	"math/rand"
	"testing"

	"github.com/sagernet/sing-box/transport/hachimi/fec"
)

// independent loses each frame with the same probability.
func independent(random *rand.Rand, rate float64) func() bool {
	return func() bool { return random.Float64() < rate }
}

// clumped has bad spells of so many frames on average, which lose most.
func clumped(random *rand.Rand, rate, length float64) func() bool {
	const within = 0.8
	bad, share := false, rate/within
	return func() bool {
		if bad {
			bad = random.Float64() >= 1/length
		} else {
			bad = random.Float64() < share/(1-share)/length
		}
		return bad && random.Float64() < within
	}
}

// changing goes back and forth between two paths, every so many frames.
func changing(every int, paths ...func() bool) func() bool {
	n := -1
	return func() bool {
		n++
		return paths[n/every%len(paths)]()
	}
}

// Full generations whose repairs follow the estimate, which reaches the sender
// 350 frames late (100 ms at 35 Mbit/s): what repairs cost, and how many
// generations get too few. The bounds are above what these seeds gave with
// room for others; where path changes, generations fall short before any
// estimate can know.
func TestLossWindowRepairs(t *testing.T) {
	const frames, late = 200_000, 350
	random := rand.New(rand.NewSource(11))
	for _, test := range []struct {
		name          string
		lost          func() bool
		repairs, less float64 // per source; share of generations
	}{
		{"none", independent(random, 0), 0, 0},
		{"0.2%", independent(random, 0.002), 0.05, 0.004},
		{"1%", independent(random, 0.01), 0.08, 0.005},
		{"4%", independent(random, 0.04), 0.155, 0.006},
		{"13%", independent(random, 0.13), 0.35, 0.008},
		{"20%", independent(random, 0.20), 0.52, 0.010},
		{"13% in clumps", clumped(random, 0.13, 4), 0.40, 0.10},
		{"2% and 13%", changing(4000, independent(random, 0.02), independent(random, 0.13)), 0.22, 0.065},
		{"10% and 25%", changing(3000, independent(random, 0.10), independent(random, 0.25)), 0.46, 0.095},
	} {
		var window lossWindow
		var told []uint32 // a report per block
		generations, repairs, short := 0, 0, 0
		for n := 0; n < frames; {
			var report uint32
			if due := (n - late) / lossBlock; n >= late && due > 0 {
				report = told[due-1]
			}
			extra := fec.RepairsFor(fecMaxSources, lossToRepair(report), fecSure)
			lost := 0
			for range fecMaxSources + extra {
				gone := test.lost()
				if gone {
					lost++
				}
				window.record(gone)
				if n++; n%lossBlock == 0 {
					told = append(told, packLoss(window.rate, window.weight))
				}
			}
			if n < 2000 { // still learning
				continue
			}
			generations++
			repairs += extra
			if lost > extra {
				short++
			}
		}
		cost, less := float64(repairs)/float64(generations*fecMaxSources), float64(short)/float64(generations)
		t.Logf("%-14s repairs %4.1f%% of sources, %.2f%% of generations short", test.name, cost*100, less*100)
		if cost > test.repairs || less > test.less {
			t.Errorf("%s: want at most %.1f%% and %.2f%%", test.name, test.repairs*100, test.less*100)
		}
	}
}

// A path that suddenly loses much more is noticed within a few blocks, and
// nothing of the old one is left in the estimate.
func TestLossWindowChange(t *testing.T) {
	random := rand.New(rand.NewSource(12))
	total := 0
	const rounds = 200
	for range rounds {
		var window lossWindow
		before, after := independent(random, 0.02), independent(random, 0.25)
		for range 2000 {
			window.record(before())
		}
		n := 0
		for ; window.rate < 0.15; n++ {
			if n > 400 {
				t.Fatalf("at %.3f after %d frames of 25%% loss", window.rate, n)
			}
			window.record(after())
		}
		total += n
	}
	t.Logf("from 2%% to 25%%: noticed after %d frames on average", total/rounds)
	if total/rounds > 80 {
		t.Errorf("noticed after %d frames on average, want at most 80", total/rounds)
	}
}

// Losses that come together are no change of the path; they make the
// estimate worth fewer frames.
func TestLossWindowClumps(t *testing.T) {
	random := rand.New(rand.NewSource(13))
	measure := func(lost func() bool) (weight float64) {
		var window lossWindow
		for range 1000 {
			window.record(lost())
		}
		const n = 50_000
		for range n {
			window.record(lost())
			weight += float64(window.weight) / n
		}
		return weight
	}
	alone, together := measure(independent(random, 0.13)), measure(clumped(random, 0.13, 4))
	t.Logf("13%% is worth %.0f frames, in clumps %.0f", alone, together)
	if alone < 400 || together > alone/2 {
		t.Errorf("13%% is worth %.0f frames, in clumps %.0f", alone, together)
	}
}

// After a loss the estimate fades with the frames that pass without another.
func TestLossWindowRareLoss(t *testing.T) {
	var window lossWindow
	window.record(true)
	last := 1.0
	for n := 1; n <= 64_000; n++ {
		window.record(false)
		if n < lossBlock-1 {
			continue // the first block is not full yet
		}
		if window.rate > last {
			t.Fatalf("from %.6f to %.6f without a loss", last, window.rate)
		}
		last = window.rate
		if n == 2000 && fec.RepairsFor(fecMaxSources, lossToRepair(packLoss(window.rate, window.weight)), fecSure) == 0 {
			t.Error("no repairs 2000 frames after a loss")
		}
	}
	if n := fec.RepairsFor(fecMaxSources, lossToRepair(packLoss(window.rate, window.weight)), fecSure); n != 0 {
		t.Errorf("%d repairs 64000 frames after a loss", n)
	}
}

func TestLossWindowGuess(t *testing.T) {
	for _, rate := range []float64{0, 0.004, 0.05, 0.17, 0.5, 1} {
		var window lossWindow
		window.guess(rate)
		if window.rate != rate || window.weight != lossGuessFrames {
			t.Errorf("%.3f: %.3f worth %d", rate, window.rate, window.weight)
		}
		if held := float64(window.sum()) / lossGuessFrames; math.Abs(held-rate) > 1.0/lossGuessFrames {
			t.Errorf("%.3f: the blocks hold %.3f", rate, held)
		}
		// A wrong one is gone soon.
		for range 512 {
			window.record(false)
		}
		if window.rate > 0.02 {
			t.Errorf("%.3f: still %.3f after 512 frames without loss", rate, window.rate)
		}
	}
}

func TestLossToRepair(t *testing.T) {
	if v := lossToRepair(packLoss(0, 512)); v != 0 {
		t.Errorf("%.4f for a path without loss", v)
	}
	for _, rate := range []float64{0.001, 0.02, 0.13, 0.3, 0.6} {
		last := 1.0
		for _, weight := range []int{16, 48, 200, 768, 60_000} {
			v := lossToRepair(packLoss(rate, weight))
			if v < rate-1.0/math.MaxUint16 || v > last {
				t.Errorf("%.3f over %d frames: %.4f, over fewer %.4f", rate, weight, v, last)
			}
			last = v
		}
		if last > rate*1.05+1e-4 {
			t.Errorf("%.3f over many frames: %.4f", rate, last)
		}
	}
	if v := lossToRepair(packLoss(1, 512)); v != fecMaxLoss {
		t.Errorf("%.4f when nothing arrives", v)
	}
}

func BenchmarkLossWindow(b *testing.B) {
	lost := independent(rand.New(rand.NewSource(14)), 0.17)
	pattern := make([]bool, 4096)
	for i := range pattern {
		pattern[i] = lost()
	}
	var window lossWindow
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		window.record(pattern[i%len(pattern)])
	}
}
