// Package fec is a systematic random linear code over GF(256) for groups of
// datagrams: the sources of a generation are sent as they are, and each repair
// is a random linear combination of all of them. A receiver that holds any k
// of a generation's sources and repairs (with independent coefficients, which
// random ones are with high probability) rebuilds the missing sources.
package fec

import (
	"bytes"
	"errors"
	"math"
)

// GF(256) with the polynomial x^8+x^4+x^3+x^2+1 (0x11D).
var (
	expTable [510]byte
	logTable [256]byte
	mulTable [256][256]byte
	invTable [256]byte
)

func init() {
	x := 1
	for i := 0; i < 255; i++ {
		expTable[i] = byte(x)
		expTable[i+255] = byte(x)
		logTable[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11D
		}
	}
	for a := 1; a < 256; a++ {
		for b := 1; b < 256; b++ {
			mulTable[a][b] = expTable[int(logTable[a])+int(logTable[b])]
		}
		invTable[a] = expTable[255-int(logTable[a])]
	}
}

func mul(a, b byte) byte { return mulTable[a][b] }

// mulAdd sets dst[i] ^= c·src[i] for i < len(src); dst must be at least as long.
func mulAdd(dst, src []byte, c byte) {
	switch c {
	case 0:
		return
	case 1:
		for i, v := range src {
			dst[i] ^= v
		}
		return
	}
	row := &mulTable[c]
	for i, v := range src {
		dst[i] ^= row[v]
	}
}

// mulRow sets dst[i] = c·dst[i].
func mulRow(dst []byte, c byte) {
	if c == 1 {
		return
	}
	row := &mulTable[c]
	for i, v := range dst {
		dst[i] = row[v]
	}
}

// Coefficients derives the k coefficients of a repair from the generation and
// the repair's seed (splitmix64); none is zero.
func Coefficients(generation uint32, seed uint16, k int) []byte {
	c := make([]byte, k)
	s := uint64(generation)<<16 | uint64(seed)
	for i := range c {
		s += 0x9E3779B97F4A7C15
		z := s
		z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
		z = (z ^ (z >> 27)) * 0x94D049BB133111EB
		z ^= z >> 31
		c[i] = byte(z)
		if c[i] == 0 {
			c[i] = 1
		}
	}
	return c
}

// MaxSources is the largest generation.
const MaxSources = 255

// SymbolSize is the repair length for sources of at most maxLen bytes: a
// two-byte length prefix and the longest source.
func SymbolSize(maxLen int) int { return maxLen + 2 }

func putSymbol(dst, source []byte) {
	dst[0] = byte(len(source) >> 8)
	dst[1] = byte(len(source))
	copy(dst[2:], source)
}

// Encode returns the repair of the given sources (in index order) for coefficients c.
func Encode(sources [][]byte, c []byte) []byte {
	e := 0
	for _, s := range sources {
		e = max(e, SymbolSize(len(s)))
	}
	out := make([]byte, e)
	symbol := make([]byte, e)
	for i, s := range sources {
		clear(symbol)
		putSymbol(symbol, s)
		mulAdd(out, symbol[:SymbolSize(len(s))], c[i])
	}
	return out
}

var ErrMismatch = errors.New("fec: repair does not match the generation")

type repair struct {
	coeffs []byte
	data   []byte
}

// Decoder collects one generation and rebuilds missing sources.
type Decoder struct {
	k       int // 0 until a repair says it
	e       int
	sources map[int][]byte
	repairs []repair
	done    bool
}

func NewDecoder() *Decoder { return &Decoder{sources: make(map[int][]byte)} }

// Has reports whether source i is held (received or rebuilt).
func (d *Decoder) Has(i int) bool { _, ok := d.sources[i]; return ok }

// Done reports whether every source is held.
func (d *Decoder) Done() bool { return d.done }

// Missing counts the sources not held. closed: a repair said how many there
// are; without one only holes before the last source received count.
func (d *Decoder) Missing() (n int, closed bool) {
	if d.k > 0 {
		return d.k - len(d.sources), true
	}
	last := -1
	for i := range d.sources {
		last = max(last, i)
	}
	return last + 1 - len(d.sources), false
}

// AddSource records a received source and returns the sources it lets the
// decoder rebuild with the repairs already held. The decoder keeps the slice.
func (d *Decoder) AddSource(i int, b []byte) (map[int][]byte, error) {
	if i < 0 || i >= MaxSources || d.Has(i) || (d.k > 0 && i >= d.k) {
		return nil, nil
	}
	d.sources[i] = b
	d.checkDone()
	if d.done || len(d.repairs) == 0 {
		return nil, nil
	}
	return d.solve()
}

func (d *Decoder) checkDone() {
	if d.k > 0 && len(d.sources) >= d.k {
		d.done = true
		d.repairs = nil
	}
}

// AddRepair records a repair of k sources and returns the sources it lets the
// decoder rebuild, by index. The decoder keeps coded.
func (d *Decoder) AddRepair(k int, coeffs, coded []byte) (map[int][]byte, error) {
	if k <= 0 || k > MaxSources || len(coeffs) != k || len(coded) < 2 {
		return nil, ErrMismatch
	}
	if d.k == 0 {
		d.k, d.e = k, len(coded)
		for i := range d.sources {
			if i >= k {
				delete(d.sources, i)
			}
		}
	} else if d.k != k || d.e != len(coded) {
		return nil, ErrMismatch
	}
	d.checkDone()
	if d.done {
		return nil, nil
	}
	// A repair held already adds nothing, however often it comes: networks
	// duplicate datagrams, and anyone who saw one can send it again.
	for _, r := range d.repairs {
		if bytes.Equal(r.coeffs, coeffs) {
			return nil, nil
		}
	}
	if len(d.repairs) >= MaxRepairs {
		return nil, nil
	}
	d.repairs = append(d.repairs, repair{coeffs, coded})
	return d.solve()
}

func (d *Decoder) solve() (map[int][]byte, error) {
	var missing []int
	for i := 0; i < d.k; i++ {
		if !d.Has(i) {
			missing = append(missing, i)
		}
	}
	m := len(missing)
	if m == 0 || len(d.repairs) < m {
		return nil, nil
	}
	// Reduce each repair to a combination of the missing sources only.
	symbol := make([]byte, d.e)
	rows := make([][]byte, len(d.repairs)) // coefficients over missing
	data := make([][]byte, len(d.repairs))
	for r, rep := range d.repairs {
		row := make([]byte, m)
		for j, i := range missing {
			row[j] = rep.coeffs[i]
		}
		v := append([]byte(nil), rep.data...)
		for i, s := range d.sources {
			if i >= d.k || SymbolSize(len(s)) > d.e {
				continue
			}
			clear(symbol)
			putSymbol(symbol, s)
			mulAdd(v, symbol[:SymbolSize(len(s))], rep.coeffs[i])
		}
		rows[r], data[r] = row, v
	}
	// Gaussian elimination to reduced row echelon form.
	rank := 0
	for col := 0; col < m && rank < len(rows); col++ {
		pivot := -1
		for r := rank; r < len(rows); r++ {
			if rows[r][col] != 0 {
				pivot = r
				break
			}
		}
		if pivot < 0 {
			continue
		}
		rows[rank], rows[pivot] = rows[pivot], rows[rank]
		data[rank], data[pivot] = data[pivot], data[rank]
		inv := invTable[rows[rank][col]]
		mulRow(rows[rank], inv)
		mulRow(data[rank], inv)
		for r := range rows {
			if r != rank && rows[r][col] != 0 {
				c := rows[r][col]
				mulAdd(rows[r], rows[rank], c)
				mulAdd(data[r], data[rank], c)
			}
		}
		rank++
	}
	if rank < m {
		return nil, nil // not yet independent: wait for more repairs
	}
	rebuilt := make(map[int][]byte, m)
	for j, i := range missing {
		// Row j has its pivot in column j (full rank, in order).
		v := data[j]
		n := int(v[0])<<8 | int(v[1])
		if n == 0 || n+2 > len(v) {
			return nil, ErrMismatch
		}
		s := append([]byte(nil), v[2:2+n]...)
		d.sources[i] = s
		rebuilt[i] = s
	}
	d.done = true
	d.repairs = nil
	return rebuilt, nil
}

// MaxRepairs caps the repairs of one generation.
const MaxRepairs = 64

// RepairsFor returns the fewest repairs r for which a generation of k sources
// sent with r repairs over a path losing each datagram independently with
// probability loss is whole with probability at least target: at most r of
// the k+r datagrams lost. Capped at MaxRepairs.
func RepairsFor(k int, loss, target float64) int {
	return repairsFor(k, loss, target, MaxRepairs)
}

// RepairsInClumps is RepairsFor on a path that loses clump times as unevenly
// as one with independent losses (the ratio of the variances): as if datagrams
// were lost or not in bundles of that size. Capped at limit.
func RepairsInClumps(k int, loss, clump, target float64, limit int) int {
	if clump <= 1 || k <= 1 {
		return repairsFor(k, loss, target, limit)
	}
	bundles := max(1, int(math.Round(float64(k)/clump)))
	size := min(clump, float64(k)) // fewer datagrams than one bundle
	return min(limit, int(math.Ceil(size*float64(repairsFor(bundles, loss, target, limit)))))
}

func repairsFor(k int, loss, target float64, limit int) int {
	if k <= 0 || loss <= 0 {
		return 0
	}
	loss = min(loss, 0.8)
	// Whole with r repairs: at most r datagrams are lost before k arrive. The
	// chance that exactly n are, summed over n.
	term := math.Pow(1-loss, float64(k))
	whole := term
	for r := 0; r < limit; r++ {
		if whole >= target {
			return r
		}
		term *= loss * float64(k+r) / float64(r+1)
		whole += term
	}
	return limit
}
