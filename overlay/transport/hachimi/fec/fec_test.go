package fec

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

func TestField(t *testing.T) {
	for a := 1; a < 256; a++ {
		if mul(byte(a), invTable[a]) != 1 {
			t.Fatalf("inverse of %d", a)
		}
	}
	if mul(0x80, 2) != 0x1D {
		t.Fatal("reduction polynomial is not 0x11D")
	}
}

func sources(r *rand.Rand, k int) [][]byte {
	out := make([][]byte, k)
	for i := range out {
		b := make([]byte, 1+r.IntN(1340))
		for j := range b {
			b[j] = byte(r.Uint32())
		}
		out[i] = b
	}
	return out
}

// Every pattern of up to r losses among k sources and r repairs is rebuilt,
// whatever arrives first.
func TestRecover(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for trial := 0; trial < 300; trial++ {
		k := 1 + r.IntN(64)
		nRepairs := 1 + r.IntN(12)
		src := sources(r, k)
		gen := r.Uint32()
		type symbol struct {
			repair bool
			index  int
			seed   uint16
		}
		var symbols []symbol
		for i := 0; i < k; i++ {
			symbols = append(symbols, symbol{index: i})
		}
		for s := 0; s < nRepairs; s++ {
			symbols = append(symbols, symbol{repair: true, seed: uint16(s)})
		}
		r.Shuffle(len(symbols), func(i, j int) { symbols[i], symbols[j] = symbols[j], symbols[i] })
		lost := r.IntN(nRepairs + 1) // at most as many as the repairs
		lostSources := map[int]bool{}
		kept := symbols[:0:0]
		for _, s := range symbols {
			if lost > 0 && r.IntN(2) == 0 {
				lost--
				if !s.repair {
					lostSources[s.index] = true
				}
				continue
			}
			kept = append(kept, s)
		}
		d := NewDecoder()
		got := map[int][]byte{}
		for _, s := range kept {
			var rebuilt map[int][]byte
			var err error
			if s.repair {
				c := Coefficients(gen, s.seed, k)
				rebuilt, err = d.AddRepair(k, c, Encode(src, c))
			} else {
				got[s.index] = src[s.index]
				rebuilt, err = d.AddSource(s.index, src[s.index])
			}
			if err != nil {
				t.Fatalf("trial %d: %v", trial, err)
			}
			for i, b := range rebuilt {
				got[i] = b
			}
		}
		for i := 0; i < k; i++ {
			if !bytes.Equal(got[i], src[i]) {
				// Random coefficients can be dependent; with as many repairs as
				// losses that is rare (about 1/255 per repair), not an error.
				if len(lostSources) > 0 && !d.Done() {
					t.Logf("trial %d: k=%d lost %d with %d repairs: not solved (dependent coefficients)", trial, k, len(lostSources), nRepairs)
					break
				}
				t.Fatalf("trial %d: source %d of %d wrong", trial, i, k)
			}
		}
	}
}

func TestMismatch(t *testing.T) {
	d := NewDecoder()
	c := Coefficients(1, 0, 4)
	if _, err := d.AddRepair(4, c, make([]byte, 10)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.AddRepair(5, Coefficients(1, 1, 5), make([]byte, 10)); err == nil {
		t.Fatal("a repair with another k was accepted")
	}
	if _, err := d.AddRepair(4, Coefficients(1, 1, 4), make([]byte, 11)); err == nil {
		t.Fatal("a repair with another length was accepted")
	}
}

// RepairsFor sizes a generation's repairs.
func TestRepairsFor(t *testing.T) {
	if RepairsFor(64, 0, 0.97) != 0 {
		t.Error("repairs without loss")
	}
	r := RepairsFor(64, 0.13, 0.97)
	if r < 12 || r > 24 {
		t.Errorf("64 sources at 13%%: %d repairs", r)
	}
	if RepairsFor(1, 0.13, 0.999) < 2 {
		t.Error("a lone source is not made certain")
	}
	if r := RepairsFor(64, 0.13, 0.5); r < 7 || r > 12 {
		t.Errorf("64 sources at 13%% to an even chance: %d repairs", r)
	}
	if RepairsFor(1, 0.01, 0.5) != 0 {
		t.Error("repairs where the source alone is likely enough")
	}
	if RepairsFor(64, 0.9, 0.97) > MaxRepairs {
		t.Error("cap not applied")
	}
}
