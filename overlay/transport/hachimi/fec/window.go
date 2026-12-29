package fec

import (
	"crypto/subtle"
	"encoding/binary"
	"math/bits"
	"slices"
)

// The same code without generations: sources are numbered through, and a
// repair is a random linear combination of the latest ones, however many they
// are (sliding window codes, RFC 8681 and RFC 9407). Any repair stands in for
// any one lost source it covers.

// Span is how many sources, counted back from the newest, a receiver keeps,
// and so the most a repair can cover. A divisor of 2^32: numbers wrap.
const Span = 256

// Sources holds the latest sources a sender numbered.
type Sources struct {
	symbols [Span][]byte
	mixer   mixer
}

// Put keeps a copy of source number n.
func (s *Sources) Put(n uint32, source []byte) {
	s.symbols[n%Span] = setSymbol(s.symbols[n%Span], source)
}

// AppendRepair appends the repair of the count sources up to newest. With the
// same seed it is the same again.
func (s *Sources) AppendRepair(b []byte, newest uint32, count int, seed uint16) []byte {
	first := newest + 1 - uint32(count)
	size := 0
	for i := range uint32(count) {
		size = max(size, len(s.symbols[(first+i)%Span]))
	}
	s.mixer.reset(size)
	for i, c := range Coefficients(newest, seed, count) {
		s.mixer.add(s.symbols[(first+uint32(i))%Span], c)
	}
	return append(b, s.mixer.sum()...)
}

func setSymbol(b, source []byte) []byte {
	b = slices.Grow(b[:0], SymbolSize(len(source)))[:SymbolSize(len(source))]
	putSymbol(b, source)
	return b
}

// mixer sums many symbols, each times its own coefficient. It adds a symbol
// to one plane for every bit set in the coefficient and multiplies the planes
// by their powers of two once, at the end: some four XORs of whole words per
// symbol in place of a table lookup per byte.
type mixer struct {
	size   int
	planes [8][]byte
}

func (m *mixer) reset(size int) {
	m.size = size
	words := (size + 7) &^ 7
	for i := range m.planes {
		if cap(m.planes[i]) < words {
			m.planes[i] = make([]byte, words)
			continue
		}
		m.planes[i] = m.planes[i][:words]
		clear(m.planes[i])
	}
}

// add takes a symbol of at most the size of the sum.
func (m *mixer) add(symbol []byte, c byte) {
	for ; c != 0; c &= c - 1 {
		plane := m.planes[bits.TrailingZeros8(c)]
		subtle.XORBytes(plane, plane, symbol)
	}
}

// sum returns the result, which is good until the next reset.
func (m *mixer) sum() []byte {
	total := m.planes[7]
	for bit := 6; bit >= 0; bit-- {
		for i := 0; i < len(total); i += 8 {
			v := binary.LittleEndian.Uint64(total[i:])
			carry := v >> 7 & 0x0101010101010101
			binary.LittleEndian.PutUint64(total[i:], v<<1&^0x0101010101010101^carry*0x1D)
		}
		subtle.XORBytes(total, total, m.planes[bit])
	}
	return total[:m.size]
}

// Rebuilder keeps the latest sources a receiver got and rebuilds missing ones
// from repairs.
//
// Every repair it cannot use up yet is an equation over missing sources. The
// equations are kept so that no two begin with the same source and no two end
// with the same (the minimal span form of trellis decoding, R. J. McEliece,
// 1996). Any sum of them then begins where one of them does and ends where one
// does, so a source that the repairs determine stands alone in an equation: it
// is enough to look for those. And when the oldest source is given up, just
// one equation goes with it.
type Rebuilder struct {
	started   bool
	first     uint32 // the oldest number known to exist
	newest    uint32
	stale     int // sources in a row from before the span
	held      [Span]bool
	covered   [Span]bool // missing, and a repair of it arrived
	symbols   [Span][]byte
	equations [Span]*equation // by the newest source in them
	mixer     mixer

	lastGone uint32 // the last source given up
	// Sources given up, by whether a repair of them had arrived, and how many
	// runs of neighbours the covered ones came in.
	Bare, Short, Runs uint32
}

type equation struct {
	coeffs [Span]byte // by number mod Span; zero for sources held
	data   []byte
}

// staleLimit is after how many sources in a row from before the span the
// sender is taken to have started again from another number.
const staleLimit = 8

// place says whether n is within the span, moving the span up to it.
func (r *Rebuilder) place(n uint32) bool {
	if !r.started {
		r.started, r.first, r.newest = true, n, n
		return true
	}
	ahead := int32(n - r.newest)
	if ahead <= -Span {
		return false
	}
	if int32(n-r.first) < 0 {
		r.first = n
	}
	if skipped := ahead - Span; skipped > 0 {
		// Of these nothing will ever arrive that is of use.
		for range uint32(Span) {
			r.moveUp()
		}
		r.Bare += uint32(skipped)
		r.newest += uint32(skipped)
		r.first = r.newest + 1 - Span
	}
	for int32(n-r.newest) > 0 {
		r.moveUp()
	}
	return true
}

// moveUp makes room for the next number and gives up the oldest.
func (r *Rebuilder) moveUp() {
	r.newest++
	i := r.newest % Span // the slot of the number that leaves
	gone := r.newest - Span
	if !r.held[i] {
		r.giveUp(gone)
	}
	r.held[i], r.covered[i] = false, false
	if int32(gone-r.first) >= 0 {
		r.first = gone + 1
	}
}

func (r *Rebuilder) giveUp(n uint32) {
	i := n % Span
	if int32(n-r.first) >= 0 {
		if r.covered[i] {
			r.Short++
			if r.Runs == 0 || r.lastGone+1 != n {
				r.Runs++
			}
			r.lastGone = n
		} else {
			r.Bare++
		}
	}
	for slot, e := range &r.equations {
		if e != nil && e.coeffs[i] != 0 {
			r.equations[slot] = nil
		}
	}
}

// Source records source n. It returns those it makes it possible to rebuild,
// oldest first; the slices are the caller's.
func (r *Rebuilder) Source(n uint32, source []byte) [][]byte {
	if len(source) == 0 {
		return nil
	}
	if !r.place(n) {
		if r.stale++; r.stale < staleLimit {
			return nil
		}
		*r = Rebuilder{Bare: r.Bare, Short: r.Short, Runs: r.Runs, mixer: r.mixer}
		r.place(n)
	}
	r.stale = 0
	i := n % Span
	if r.held[i] {
		return nil
	}
	r.symbols[i] = setSymbol(r.symbols[i], source)
	r.held[i] = true
	r.settle(i)
	return r.rebuild()
}

// Repair takes the repair of count sources up to newest, made with seed, and
// returns what it rebuilds, like Source.
func (r *Rebuilder) Repair(newest uint32, count int, seed uint16, coded []byte) [][]byte {
	if count <= 0 || count > Span || len(coded) <= SymbolSize(0) || !r.place(newest) {
		return nil
	}
	first := newest + 1 - uint32(count)
	if int32(first-(r.newest+1-Span)) < 0 {
		return nil // covers sources given up
	}
	if int32(first-r.first) < 0 {
		r.first = first
	}
	missing := 0
	for k := range uint32(count) {
		if i := (first + k) % Span; !r.held[i] {
			r.covered[i] = true
			missing++
		} else if len(r.symbols[i]) > len(coded) {
			return nil // not a repair of these
		}
	}
	if missing == 0 {
		return nil
	}
	e := new(equation)
	r.mixer.reset(len(coded))
	r.mixer.add(coded, 1)
	for k, c := range Coefficients(newest, seed, count) {
		if i := (first + uint32(k)) % Span; r.held[i] {
			r.mixer.add(r.symbols[i], c)
		} else {
			e.coeffs[i] = c
		}
	}
	e.data = slices.Clone(r.mixer.sum())
	r.store(e)
	return r.rebuild()
}

// settle puts source i, now held, into the equations.
func (r *Rebuilder) settle(i uint32) {
	for _, e := range &r.equations {
		if e != nil && e.coeffs[i] != 0 {
			e.add(r.symbols[i], e.coeffs[i])
			e.coeffs[i] = 0
		}
	}
	if e := r.equations[i]; e != nil {
		r.equations[i] = nil
		r.store(e)
	}
}

// store reduces an equation until it ends where no other does. One that says
// nothing new disappears.
func (r *Rebuilder) store(e *equation) {
	for k := range uint32(Span) {
		i := (r.newest - k) % Span
		if e.coeffs[i] == 0 {
			continue
		}
		if r.equations[i] == nil {
			r.equations[i] = e
			return
		}
		e.subtract(r.equations[i], i)
	}
}

// rebuild restores the form after a change and takes out the sources that
// stand alone. It goes from the oldest end to the newest: an equation changes
// only by others that end before it, and a source found is only in those that
// end after it.
func (r *Rebuilder) rebuild() (rebuilt [][]byte) {
	var beginning [Span]*equation
	for k := range uint32(Span) {
		i := (r.newest + 1 + k) % Span
		e := r.equations[i]
		if e == nil {
			continue
		}
		begin := r.begin(e)
		for beginning[begin] != nil {
			e.subtract(beginning[begin], begin)
			begin = r.begin(e)
		}
		if begin != i {
			beginning[begin] = e
			continue
		}
		r.equations[i] = nil
		mulRow(e.data, invTable[e.coeffs[i]])
		n := int(e.data[0])<<8 | int(e.data[1])
		if n == 0 || SymbolSize(n) > len(e.data) {
			continue // not made from these sources
		}
		r.symbols[i], r.held[i] = e.data[:SymbolSize(n)], true
		rebuilt = append(rebuilt, slices.Clone(e.data[SymbolSize(0):SymbolSize(n)]))
		r.settle(i)
	}
	return rebuilt
}

// begin returns the oldest source in an equation.
func (r *Rebuilder) begin(e *equation) uint32 {
	i := (r.newest + 1) % Span
	for e.coeffs[i] == 0 {
		i = (i + 1) % Span
	}
	return i
}

// subtract takes other out of e so that source i disappears from it.
func (e *equation) subtract(other *equation, i uint32) {
	c := mul(e.coeffs[i], invTable[other.coeffs[i]])
	mulAdd(e.coeffs[:], other.coeffs[:], c)
	e.add(other.data, c)
}

// add adds c times a symbol; a shorter one ends in zeros.
func (e *equation) add(symbol []byte, c byte) {
	if short := len(symbol) - len(e.data); short > 0 {
		e.data = append(e.data, make([]byte, short)...)
	}
	mulAdd(e.data, symbol, c)
}
