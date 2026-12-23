package hachimi

import (
	"encoding/binary"
	"math/rand"
	"sync"
	"testing"
	"time"
)

// fecPair is a sender and a receiver over a hop that loses a share of the
// sender's frames; what the receiver says comes back at once.
type fecPair struct {
	a, b             *fecSender
	aRecv, bRecv     *fecReceiver
	aStats, bStats   FECStats
	mu               sync.Mutex
	random           *rand.Rand
	delivered        map[uint32]bool
	sources, repairs int
}

func newFECPair(loss float64) *fecPair {
	p := &fecPair{random: rand.New(rand.NewSource(5)), delivered: make(map[uint32]bool)}
	p.aRecv, p.bRecv = newFECReceiver(&p.aStats, nil), newFECReceiver(&p.bStats, nil)
	p.a = newFECSender(func(frame []byte) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		switch frame[0] &^ fecReportFlag {
		case fecSourceFrame:
			p.sources++
		case fecRepairFrame:
			p.repairs++
		}
		if p.random.Float64() < loss {
			return nil
		}
		packet, rebuilt := p.bRecv.receive(append([]byte(nil), frame...))
		if packet != nil {
			rebuilt = append(rebuilt, packet)
		}
		for _, b := range rebuilt {
			p.delivered[binary.BigEndian.Uint32(b)] = true
		}
		p.bRecv.serve(p.b, time.Now())
		if p.bStats.reportDue.Swap(false) { // would ride on b's data
			p.aStats.told.Store(p.bStats.measured.Load())
		}
		return nil
	}, &p.aStats)
	p.b = newFECSender(func(frame []byte) error { // from serve, under mu
		p.aRecv.receive(append([]byte(nil), frame...))
		p.aRecv.serve(p.a, time.Now())
		return nil
	}, &p.bStats)
	return p
}

// idle waits until everything the sender owes has gone.
func (p *fecPair) idle(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(fecTailQuiet) {
		p.a.mu.Lock()
		done := p.a.unsent == 0 && !p.a.coding && !p.a.tail && len(p.a.sources) == 0
		p.a.mu.Unlock()
		if done {
			return
		}
	}
	t.Fatal("the sender did not fall idle")
}

// Bulk data over a path that loses a fifth goes with fewer repairs, and what
// falls short is topped up: nearly nothing is left for QUIC to send again.
func TestFECDeficit(t *testing.T) {
	p := newFECPair(0.2)
	defer p.a.close()
	defer p.b.close()
	// Both ends learn of each other from the first tallies.
	p.b.sendTally(new(fecTally))
	p.bStats.answers.Store(true)
	if !p.aStats.answers.Load() {
		t.Fatal("the tally did not say that the peer answers")
	}
	const size = 300
	n := 0
	send := func(generations int) {
		for range generations {
			for range fecMaxSources {
				packet := make([]byte, size)
				binary.BigEndian.PutUint32(packet, uint32(n))
				n++
				if err := p.a.send(packet); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	send(fecBulk/size/fecMaxSources + 2)
	p.mu.Lock()
	sources, repairs := p.sources, p.repairs
	p.mu.Unlock()
	send(60)
	p.mu.Lock()
	early := float64(repairs) / float64(sources)
	bulk := float64(p.repairs-repairs) / float64(p.sources-sources)
	p.mu.Unlock()
	time.Sleep(3 * fecTailQuiet)
	p.idle(t)
	p.mu.Lock()
	defer p.mu.Unlock()
	missing := n - len(p.delivered)
	t.Logf("repairs %.0f%% of sources at first, %.0f%% in bulk, topped up %d; %d of %d packets missing", early*100, bulk*100, p.aStats.ToppedUp.Load(), missing, n)
	if p.aStats.ToppedUp.Load() == 0 {
		t.Error("nothing topped up")
	}
	if bulk > early*0.85 {
		t.Errorf("repairs went from %.2f to %.2f of the sources only", early, bulk)
	}
	if missing > n/200 {
		t.Errorf("%d of %d packets missing", missing, n)
	}
}

// With a peer that does not say it answers, and on a path that loses little,
// nothing changes: no generation is kept and QUIC is not asked for patience.
func TestFECDeficitUnused(t *testing.T) {
	for _, c := range []struct {
		name    string
		answers bool
		loss    float64
	}{{"old peer", false, 0.2}, {"little loss", true, 0.01}, {"used", true, 0.2}} {
		var stats FECStats
		s := newFECSender(func([]byte) error { return nil }, &stats)
		stats.answers.Store(c.answers)
		stats.told.Store(packLoss(c.loss, 512))
		for range 2 * fecBulk / 1000 {
			if err := s.send(make([]byte, 1000)); err != nil {
				t.Fatal(err)
			}
		}
		used := c.answers && c.loss >= fecDeficitLoss
		s.mu.Lock()
		kept := len(s.kept)
		s.mu.Unlock()
		eighths, size := stats.patience()
		if (kept > 0) != used || (eighths > 0) != used || used && size != fecMinProtected {
			t.Errorf("%s: %d generations kept, patience %d eighths from %d bytes", c.name, kept, eighths, size)
		}
		s.close()
	}
}

// A tally without features, as an older version sends it, is read as before.
func TestFECOldTally(t *testing.T) {
	for _, features := range []bool{false, true} {
		var stats FECStats
		r := newFECReceiver(&stats, nil)
		frame := (&fecTally{arrived: 7}).append([]byte{fecTallyFrame, 0, 0})
		if features {
			frame = binary.BigEndian.AppendUint32(frame, fecAnswers)
		}
		r.receive(frame)
		if peer := stats.peer.Load(); peer == nil || peer.arrived != 7 || stats.answers.Load() != features {
			t.Fatalf("features %v: tally %v, answers %v", features, peer, stats.answers.Load())
		}
	}
}
