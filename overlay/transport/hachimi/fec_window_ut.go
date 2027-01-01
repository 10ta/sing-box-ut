package hachimi

// How many repairs a sender with windows sends, and when. See fec_ut.go for
// the frames.
//
// There is one rule. Every packet has a time by which it should be safe. From
// then on, counted from any earlier packet to it, enough repairs must have
// been sent to make up for what the path loses of so many, with probability
// fecSure. When a repair falls due it covers every packet of the last
// fecWindowTime, so that it stands in for any one of them.
//
//   - In a steady flow that puts single repairs between the packets, as many
//     as the path loses and a margin over the hundreds of packets that share
//     them. At most one repair follows a packet: when the measured loss jumps,
//     the rule wants a hundred more for the packets already sent. All at once
//     they overflow the port, which raises the loss measured and calls for
//     still more.
//   - A packet that nothing has followed when its time is up was the last one.
//     Then the losses are taken to come together as they did so far
//     (lossWindow.clump): a shortfall now waits a round trip for QUIC. To take
//     a shorter silence for the end costs a third of the data on a lossy path:
//     repairs hold up the data behind them (max_mbps), which looks like an end
//     and calls for more repairs.
//   - A small packet, below fecSmall, may be an acknowledgment, which the next
//     one replaces, or a keystroke, which nothing does; below QUIC the two look
//     alike. It gets more time, fecSmallTime, and a flow of acknowledgments
//     is no string of last packets then.

import (
	"encoding/binary"
	"math"
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/fec"
)

const (
	fecTime      = 6 * time.Millisecond // 2 ms are too few for an end, see above
	fecSmallTime = 10 * time.Millisecond
	// How far back a repair reaches: at most so long and so many packets. What
	// is older QUIC sends again by itself.
	fecWindowTime = 60 * time.Millisecond
	fecWindowMost = 240
	// So few need a wide margin, which a slow path has no room for: under a
	// cap these get less in a steady flow, and QUIC sends the rest again.
	fecFew     = 80
	fecFewSure = 0.9

	fecWindowBody = 4 // number
	// Fields after the tally, by which an end says what it can read.
	fecAbilitiesSize = 4
	fecReadsWindows  = 1 << 0
)

// fecWindow is the sending side of one path.
type fecWindow struct {
	held    fec.Sources
	next    uint32 // the number of the next source
	due     uint32 // sources before it are due
	repairs uint32 // sent so far
	sent    [fec.Span]fecSent
	flowing fecNeed
	ending  fecNeed
}

type fecSent struct {
	at      time.Time
	repairs uint32 // sent before it
	small   bool
}

// put numbers a packet.
func (w *fecWindow) put(p []byte, now time.Time) (number uint32) {
	number = w.next
	w.held.Put(number, p)
	w.sent[number%fec.Span] = fecSent{now, w.repairs, len(p) < fecSmall}
	w.next++
	if w.next-w.due > fecWindowMost/2 {
		w.due = w.next - fecWindowMost/2 // a fast path, or a burst
	}
	for n := w.due; n != w.next; n++ {
		s := &w.sent[n%fec.Span]
		switch age := now.Sub(s.at); {
		case age < fecTime:
			return number
		case !s.small || age >= fecSmallTime:
			w.due = n + 1
		}
	}
	return number
}

// reach returns how many sources a repair covers now.
func (w *fecWindow) reach(now time.Time) (count int) {
	for count < fecWindowMost && uint32(count) != w.next {
		if s := &w.sent[(w.next-1-uint32(count))%fec.Span]; now.Sub(s.at) > fecWindowTime {
			break
		}
		count++
	}
	return count
}

// missing returns how many repairs to send now and how many sources each
// covers. end: nothing follows. capped: the path has no room for more.
func (w *fecWindow) missing(now time.Time, report uint32, clump float64, capped, end bool) (repairs, count int) {
	need := &w.flowing
	if end {
		need = &w.ending
		w.due = w.next
	} else {
		clump = 1
	}
	count = w.reach(now)
	sure := fecSure
	if capped && !end && count < fecFew {
		sure = fecFewSure
	}
	need.set(lossToRepair(report), clump, sure)
	later := int(w.next - w.due) // not due yet
	for k := later + 1; k <= count; k++ {
		since := int(w.repairs - w.sent[(w.next-uint32(k))%fec.Span].repairs)
		repairs = max(repairs, need.of(k-later)-since)
		if repairs > 0 && !end {
			return 1, count
		}
	}
	return repairs, count
}

// append adds the body of the next repair to a frame.
func (w *fecWindow) append(frame []byte, count int) []byte {
	newest, seed := w.next-1, uint16(w.repairs)
	w.repairs++
	frame = binary.BigEndian.AppendUint32(frame, newest)
	frame = append(frame, byte(count))
	frame = binary.BigEndian.AppendUint16(frame, seed)
	return w.held.AppendRepair(frame, newest, count, seed)
}

// fecNeed remembers how many repairs so many sources need at the last loss.
type fecNeed struct {
	loss, clump, sure float64
	repairs           [fecWindowMost + 1]int16 // one more than needed; 0: not known
}

func (n *fecNeed) set(loss, clump, sure float64) {
	loss = math.Ceil(loss*1000) / 1000
	if loss != n.loss || clump != n.clump || sure != n.sure {
		*n = fecNeed{loss: loss, clump: clump, sure: sure}
	}
}

func (n *fecNeed) of(k int) int {
	if n.repairs[k] == 0 {
		// Never more than sources, but for a few.
		n.repairs[k] = 1 + int16(fec.RepairsInClumps(k, n.loss, n.clump, n.sure, max(k, fec.MaxRepairs)))
	}
	return int(n.repairs[k]) - 1
}

// Clumps travel in a byte of sixteenths, after the report.
func packClump(clump float64) byte {
	return byte(math.Round(min(max(clump, 1), lossClumpMax) * 16))
}

func unpackClump(b byte) float64 { return min(max(float64(b)/16, 1), lossClumpMax) }
