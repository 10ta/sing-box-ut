package congestion

import (
	"testing"

	"github.com/sagernet/quic-go/congestion"
)

func TestLossRuns(t *testing.T) {
	lost := func(from, to congestion.PacketNumber) (list []congestion.LostPacketInfo) {
		for pn := from; pn <= to; pn++ {
			list = append(list, congestion.LostPacketInfo{PacketNumber: pn})
		}
		return list
	}
	var r lossRuns
	var cut []congestion.PacketNumber
	mark := func(list []congestion.LostPacketInfo) int {
		cut = cut[:0]
		r.mark(list, func(pn congestion.PacketNumber) { cut = append(cut, pn) })
		return len(cut)
	}
	if n := mark(append(lost(1, 16), lost(18, 30)...)); n != 0 {
		t.Errorf("%d cut out of runs of 16 and 13", n)
	}
	if n := mark(append(lost(31, 40), lost(50, 80)...)); n != 41 {
		t.Errorf("%d cut, want the 10 that go on from the last report and the run of 31", n)
	}
	if n := mark(lost(90, 95)); n != 0 {
		t.Errorf("%d cut after a gap", n)
	}
}

// The same share of the packets lost says more the more often it happened.
func TestLossAccountExceeds(t *testing.T) {
	account := func(total, lost, run int) *lossAccount {
		a := new(lossAccount)
		every := total
		if lost > 0 {
			every = total * run / lost
		}
		for i := range total {
			a.add(congestion.PacketNumber(i), lost > 0 && i%every < run)
		}
		return a
	}
	quiet := account(6000, 60, 1)
	for _, c := range []struct {
		lost, run int
		want      bool
	}{{200, 1, true}, {200, 2, true}, {200, 8, true}, {200, 100, false}, {200, 200, false}, {20, 1, false}, {50, 1, false}} {
		a := account(1000, c.lost, c.run)
		if int(a.lost) != c.lost {
			t.Fatalf("%d lost, want %d", a.lost, c.lost)
		}
		if got := a.exceeds(quiet, 0.05); got != c.want {
			t.Errorf("%d of 1000 in runs of %d against 1%%: %v", c.lost, c.run, got)
		}
	}
	if new(lossAccount).exceeds(quiet, 0) || quiet.exceeds(new(lossAccount), 0) {
		t.Error("nothing measured says nothing")
	}
}
