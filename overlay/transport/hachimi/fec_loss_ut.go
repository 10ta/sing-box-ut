package hachimi

import "math"

// What a path loses, for sizing repairs.
//
// The receiver counts lost frames in blocks and keeps as many blocks as look
// like one and the same path: the window grows while nothing changes, and
// loses its older part as soon as the two sides of some cut through it are too
// unlike each other. So a steady path is measured over many frames, and after
// a change only frames of the new path count, from the moment the change shows.
//
// Windows of a length that the data decide: Bifet and Gavaldà, "Learning from
// Time-Changing Data with Adaptive Windowing", SDM 2007. The cut is found by
// the likelihood ratio of two loss rates against one, as is usual for finding
// changes (Basseville and Nikiforov, "Detection of Abrupt Changes", 1993).

const (
	lossBlock    = fecReportEvery // frames counted together
	lossMaxBlock = 48             // blocks in the longest window

	// How much likelier, as a logarithm, two loss rates must be than one before
	// the window is cut. Less is asked for when the path got worse: repairs
	// that are missing cost a round trip, repairs too many only some traffic.
	lossCutWorse  = 6.0
	lossCutBetter = 8.0

	// Losses in clumps say less about a path than as many on their own. From
	// so many blocks on it is measured how much less, to this limit.
	lossClumpBlocks = 8
	lossClumpMax    = 6.0

	// Frames that a figure counts for which was not measured on this
	// connection: a memory or a guess.
	lossGuessFrames = 3 * lossBlock
)

type lossWindow struct {
	blocks   [lossMaxBlock]uint8 // lost frames in each full block, oldest first
	used     int
	open     int // frames in the block being filled
	openLost int

	lossy bool // anything was ever lost
	since int  // frames since the last loss

	rate   float64 // the estimate, renewed with each full block
	weight int     // independent frames it is worth
	spread float64 // the last clump
}

// guess starts the window from a rate known from elsewhere. It gives way to
// measurement like any other past.
func (w *lossWindow) guess(rate float64) {
	*w = lossWindow{rate: rate, weight: lossGuessFrames, lossy: rate > 0}
	if rate > 0 {
		w.since = int(1 / rate)
	}
	for filled := 0.0; w.used < lossGuessFrames/lossBlock; w.used++ {
		next := filled + rate*lossBlock
		w.blocks[w.used] = uint8(math.Round(next) - math.Round(filled))
		filled = next
	}
}

func (w *lossWindow) record(lost bool) {
	w.open++
	w.since++
	if lost {
		w.openLost++
		w.lossy, w.since = true, 0
	}
	if w.open < lossBlock {
		return
	}
	if w.used == lossMaxBlock {
		w.drop(1)
	}
	w.blocks[w.used] = uint8(w.openLost)
	w.used++
	w.open, w.openLost = 0, 0

	clump := w.clump()
	w.spread = clump
	if oldest := w.change(clump); oldest > 0 {
		w.drop(oldest)
	}
	total, frames := w.sum(), w.used*lossBlock
	switch {
	case total > 0:
		w.rate = float64(total) / float64(frames)
		w.weight = max(int(float64(frames)/clump), min(frames, lossGuessFrames))
	case w.lossy:
		// None in the window, but there were some before it.
		w.rate, w.weight = 1/float64(w.since), w.since
	default:
		w.rate, w.weight = 0, frames
	}
}

// drop forgets the n oldest blocks.
func (w *lossWindow) drop(n int) {
	w.used = copy(w.blocks[:], w.blocks[n:w.used])
}

func (w *lossWindow) sum() (total int) {
	for _, lost := range w.blocks[:w.used] {
		total += int(lost)
	}
	return total
}

// clump is how many times as far as with losses independent of each other the
// blocks stray. Only neighbours are compared (von Neumann's mean square
// successive difference): one change of the path in the window hardly counts.
func (w *lossWindow) clump() float64 {
	rate := float64(w.sum()) / float64(w.used*lossBlock)
	if w.used < lossClumpBlocks || rate <= 0 || rate >= 1 {
		return 1
	}
	squares := 0
	for i := 1; i < w.used; i++ {
		d := int(w.blocks[i]) - int(w.blocks[i-1])
		squares += d * d
	}
	variance := float64(squares) / float64(2*(w.used-1))
	return min(max(variance/(lossBlock*rate*(1-rate)), 1), lossClumpMax)
}

// change returns how many of the oldest blocks belong to another path than
// the rest, 0 when all are of one.
func (w *lossWindow) change(clump float64) (oldest int) {
	total, frames := w.sum(), w.used*lossBlock
	one := logLikelihood(total, frames)
	best, newer, at := clump, 0, w.used
	for blocks := 1; blocks < w.used; blocks += max(1, blocks/4) {
		for w.used-at < blocks {
			at--
			newer += int(w.blocks[at])
		}
		size := blocks * lossBlock
		gain := logLikelihood(newer, size) + logLikelihood(total-newer, frames-size) - one
		if newer*frames > total*size {
			gain /= lossCutWorse
		} else {
			gain /= lossCutBetter
		}
		if gain > best {
			best, oldest = gain, at
		}
	}
	return oldest
}

// logLikelihood of so many losses in so many frames at the rate that suits
// them best.
func logLikelihood(lost, frames int) (sum float64) {
	for _, n := range [2]int{lost, frames - lost} {
		if n > 0 {
			sum += float64(n) * math.Log(float64(n)/float64(frames))
		}
	}
	return sum
}

// packLoss packs a rate and the frames it is worth for a report: 0 says
// nothing.
func packLoss(rate float64, weight int) uint32 {
	if weight <= 0 {
		return 0
	}
	return uint32(math.Round(min(max(rate, 0), 1)*math.MaxUint16))<<16 | uint32(min(weight, math.MaxUint16))
}

func unpackLoss(v uint32) (rate float64, weight int) {
	return float64(v>>16) / math.MaxUint16, int(v & math.MaxUint16)
}

// lossToRepair is the loss that repairs are made for, from a report: the
// upper end of the Wilson score interval of one standard deviation around it
// (E. B. Wilson, 1927), which holds for few frames and rare losses too. A
// path that never lost anything needs none.
func lossToRepair(report uint32) float64 {
	rate, weight := unpackLoss(report)
	if rate <= 0 || weight == 0 {
		return 0
	}
	each := 1 / float64(weight)
	upper := (rate + each/2 + math.Sqrt(each*(rate*(1-rate)+each/4))) / (1 + each)
	return min(upper, fecMaxLoss)
}

// pathLossOf returns what the peer reports of a client's path; nil without FEC.
func pathLossOf(conn any) func() (rate float64, frames int) {
	stats := fecStatsOf(conn)
	if stats == nil {
		return nil
	}
	return func() (rate float64, frames int) { return unpackLoss(stats.told.Load()) }
}

// pathLoss is the same for a server's connection, whose path the client
// changes.
func (s *serverSession[U]) pathLoss() func() (rate float64, frames int) {
	if s.fecConn == nil {
		return nil
	}
	return func() (rate float64, frames int) {
		if stats, ok := s.fecConn.PeerStats(s.quicConn.RemoteAddr()); ok {
			return unpackLoss(stats.told.Load())
		}
		return 0, 0
	}
}
