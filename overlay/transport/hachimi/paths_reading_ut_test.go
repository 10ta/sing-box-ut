package hachimi

import (
	"testing"
	"time"
)

// The connection's latest RTT is read every round, also when no packet was
// acknowledged since: one outlier must not become the current path's median.
func TestPathRepeatedReading(t *testing.T) {
	const usual, outlier = 104 * time.Millisecond, 225 * time.Millisecond
	var w pathSamples
	for range pathCurrentMin + 2 {
		w.addReading(usual, 0)
	}
	if w.answered() != pathCurrentMin {
		t.Fatalf("%d samples, want %d: enough to compare", w.answered(), pathCurrentMin)
	}
	for range pathWindow {
		w.addReading(outlier, 0)
	}
	if got := w.median(); got != usual {
		t.Fatalf("median %v after one outlier, want %v", got, usual)
	}
	// A path that did become slower shows it with every new packet.
	for i := range pathWindow {
		w.addReading(outlier+time.Duration(i+1)*time.Microsecond, 0)
	}
	if got := w.median(); got < outlier {
		t.Fatalf("median %v, want the new RTT", got)
	}
	// After a switch the last reading is still the old path's.
	last := outlier + pathWindow*time.Microsecond
	w.reset()
	w.addReading(last, 0)
	if w.answered() != 0 {
		t.Fatal("took the old path's RTT for the new one")
	}
	w.addReading(usual, 0)
	if got := w.median(); got != usual {
		t.Fatalf("median %v, want %v", got, usual)
	}
}
