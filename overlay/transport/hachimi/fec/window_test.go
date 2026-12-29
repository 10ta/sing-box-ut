package fec

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

// The mixer agrees with the byte by byte sum.
func TestMixer(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	var held Sources
	for range 200 {
		count := 1 + r.IntN(Span)
		src := sources(r, count)
		newest, seed := r.Uint32(), uint16(r.Uint32())
		for i, s := range src {
			held.Put(newest-uint32(count-1-i), s)
		}
		want := Encode(src, Coefficients(newest, seed, count))
		if got := held.AppendRepair([]byte("head"), newest, count, seed); !bytes.Equal(got[4:], want) || string(got[:4]) != "head" {
			t.Fatalf("repair of %d sources differs", count)
		}
	}
}

// determined returns which missing sources the repairs that arrived determine:
// plain elimination over all of them, to compare with.
func determined(rows []map[uint32]byte, missing []uint32) map[uint32]bool {
	dense := make([][]byte, len(rows))
	for i, row := range rows {
		dense[i] = make([]byte, len(missing))
		for j, n := range missing {
			dense[i][j] = row[n]
		}
	}
	rank := 0
	for col := 0; col < len(missing) && rank < len(dense); col++ {
		for i := rank; i < len(dense); i++ {
			if dense[i][col] != 0 {
				dense[rank], dense[i] = dense[i], dense[rank]
				break
			}
		}
		if dense[rank][col] == 0 {
			continue
		}
		mulRow(dense[rank], invTable[dense[rank][col]])
		for i := range dense {
			if i != rank {
				mulAdd(dense[i], dense[rank], dense[i][col])
			}
		}
		rank++
	}
	found := make(map[uint32]bool)
	for _, row := range dense[:rank] {
		at, n := 0, 0
		for j, c := range row {
			if c != 0 {
				at, n = j, n+1
			}
		}
		if n == 1 {
			found[missing[at]] = true
		}
	}
	return found
}

// Whatever is lost or overtaken, the rebuilder has exactly the sources that
// the repairs it got determine, and at once.
func TestRebuilder(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 8))
	total := 0
	for trial := range 300 {
		count := 2 + r.IntN(120) // nothing leaves the span
		src := sources(r, count)
		start := -uint32(r.IntN(200)) // over the wrap
		loss := 0.05 + 0.4*r.Float64()
		reach := 1 + r.IntN(count) // how far back a repair goes
		var held Sources
		var rebuilder Rebuilder
		have := make(map[uint32]bool)
		type late struct {
			at      int
			deliver func()
		}
		var queue []late
		var rows []map[uint32]byte
		take := func(got [][]byte, what string) {
			t.Helper()
			for _, b := range got {
				ok := false
				for i, s := range src {
					if n := start + uint32(i); !have[n] && bytes.Equal(s, b) {
						have[n], ok = true, true
						total++
						break
					}
				}
				if !ok {
					t.Fatalf("trial %d: %s rebuilt what was not missing", trial, what)
				}
			}
			var missing []uint32
			for i := range src {
				if n := start + uint32(i); !have[n] {
					missing = append(missing, n)
				}
			}
			if left := determined(rows, missing); len(left) > 0 {
				t.Fatalf("trial %d: %d sources could be rebuilt after a %s", trial, len(left), what)
			}
		}
		send := func(i int, deliver func()) {
			if r.Float64() < loss {
				return
			}
			at := i
			if r.IntN(8) == 0 {
				at += r.IntN(6)
			}
			queue = append(queue, late{at, deliver})
		}
		for i, s := range src {
			n := start + uint32(i)
			held.Put(n, s)
			send(i, func() {
				if have[n] {
					rebuilder.Source(n, s)
					return
				}
				have[n] = true
				take(rebuilder.Source(n, s), "source")
			})
			for r.Float64() < loss {
				back, seed := min(i+1, reach), uint16(r.Uint32())
				coded := held.AppendRepair(nil, n, back, seed)
				row := make(map[uint32]byte)
				for k, c := range Coefficients(n, seed, back) {
					row[n+1-uint32(back)+uint32(k)] = c
				}
				send(i, func() {
					rows = append(rows, row)
					take(rebuilder.Repair(n, back, seed, coded), "repair")
				})
			}
			kept := queue[:0:0]
			for _, d := range queue {
				if d.at <= i || i == len(src)-1 {
					d.deliver()
				} else {
					kept = append(kept, d)
				}
			}
			queue = kept
		}
	}
	if total < 1000 {
		t.Fatalf("only %d sources rebuilt", total)
	}
}

// Over a long run every source is delivered, rebuilt or counted as given up,
// a gap longer than the span and a sender that starts again included.
func TestRebuilderLongRun(t *testing.T) {
	r := rand.New(rand.NewPCG(9, 10))
	var held Sources
	var rebuilder Rebuilder
	arrived, rebuilt, sent := 0, 0, 0
	run := func(from uint32, count int, loss, repairs float64) {
		for i := range uint32(count) {
			n := from + i
			source := []byte{1, byte(n >> 16), byte(n >> 8), byte(n)}
			held.Put(n, source)
			sent++
			if r.Float64() >= loss {
				arrived++
				rebuilt += len(rebuilder.Source(n, source))
			}
			if r.Float64() < repairs && r.Float64() >= loss {
				for _, b := range rebuilder.Repair(n, int(min(i+1, 200)), uint16(i), held.AppendRepair(nil, n, int(min(i+1, 200)), uint16(i))) {
					rebuilt++
					if got := uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3]); len(b) != 4 || b[0] != 1 || n&0xFFFFFF-got >= Span {
						t.Fatalf("rebuilt %x at %x", b, n)
					}
				}
			}
		}
	}
	run(0x7F0000, 20_000, 0.15, 0.25)
	if rebuilder.Short+rebuilder.Bare > 100 {
		t.Errorf("%d and %d of 20000 given up", rebuilder.Short, rebuilder.Bare)
	}
	run(0x7F0000+20_000, 20_000, 0.15, 0.15) // too few repairs
	run(0x7F0000+40_000, 1000, 1, 0)         // nothing arrives
	run(0x7F0000+41_000, 300, 0, 0)
	lost := sent - arrived - rebuilt
	if given := int(rebuilder.Short + rebuilder.Bare); given != lost || rebuilder.Bare < 900 || rebuilder.Runs == 0 || rebuilder.Runs > rebuilder.Short {
		t.Errorf("%d sources missing; given up %d with repairs in %d runs, %d without", lost, rebuilder.Short, rebuilder.Runs, rebuilder.Bare)
	}
	for _, e := range rebuilder.equations {
		if e != nil {
			t.Error("an equation is left over")
			break
		}
	}
	before := rebuilt
	run(0, 2000, 0.1, 0.3)
	if rebuilt-before < 150 {
		t.Errorf("%d sources rebuilt after the sender started again", rebuilt-before)
	}
}

// A source or a repair overtaken by later ones finds its place.
func TestRebuilderOrder(t *testing.T) {
	var held Sources
	for n := range uint32(4) {
		held.Put(n, []byte{byte(n), 7})
	}
	var rebuilder Rebuilder
	rebuilder.Source(3, []byte{3, 7})
	rebuilder.Source(1, []byte{1, 7})
	if got := rebuilder.Repair(2, 3, 9, held.AppendRepair(nil, 2, 3, 9)); got != nil {
		t.Fatalf("rebuilt %v, two are missing", got)
	}
	if got := rebuilder.Source(0, []byte{0, 7}); len(got) != 1 || !bytes.Equal(got[0], []byte{2, 7}) {
		t.Fatalf("rebuilt %v, want source 2", got)
	}
}

// A repair of something else, or too short, does no harm.
func TestRebuilderBadRepair(t *testing.T) {
	var rebuilder Rebuilder
	rebuilder.Source(5, []byte("five"))
	for _, coded := range [][]byte{nil, {0, 0}, {0, 0, 0}, make([]byte, 100), bytes.Repeat([]byte{0xFF}, 50)} {
		for _, count := range []int{-1, 0, 1, 2, Span, Span + 1} {
			rebuilder.Repair(7, count, 3, coded)
			rebuilder.Repair(4, count, 3, coded)
		}
	}
	if got := rebuilder.Source(5, []byte("five")); got != nil {
		t.Fatalf("rebuilt %q from nothing", got)
	}
}

// RepairsInClumps asks for more when losses come together, and for the same as
// RepairsFor when they do not.
func TestRepairsInClumps(t *testing.T) {
	for _, k := range []int{1, 2, 10, 64} {
		if a, b := RepairsInClumps(k, 0.1, 1, 0.99, MaxRepairs), RepairsFor(k, 0.1, 0.99); a != b {
			t.Errorf("%d sources: %d repairs, %d without clumps", k, a, b)
		}
		if a, b := RepairsInClumps(k, 0.1, 3, 0.99, 255), RepairsFor(k, 0.1, 0.99); a < b {
			t.Errorf("%d sources: %d repairs in clumps, %d alone", k, a, b)
		}
	}
	if n := RepairsInClumps(200, 0.8, 6, 0.999, 200); n != 200 {
		t.Errorf("%d repairs over the limit", n)
	}
	if n := RepairsInClumps(200, 0, 6, 0.999, 200); n != 0 {
		t.Errorf("%d repairs without loss", n)
	}
}

func BenchmarkWindowRepair(b *testing.B) {
	var held Sources
	r := rand.New(rand.NewPCG(1, 1))
	for n := range uint32(Span) {
		source := make([]byte, 1300)
		for i := range source {
			source[i] = byte(r.Uint32())
		}
		held.Put(n, source)
	}
	out := make([]byte, 0, 1500)
	b.SetBytes(240 * 1300)
	for b.Loop() {
		out = held.AppendRepair(out[:0], Span-1, 240, uint16(b.N))
	}
}
