package congestion

// What repairs of the FEC layer take of the path when no max_mbps counts
// them.
//
// BBR sees data only. While repairs are a steady share of what is sent, it
// finds what they leave and the sum fits. But they follow the loss the peer
// reports: when losses begin, the repairs grow at once, while the estimate
// keeps its largest sample for ten round trips. Data and repairs then exceed
// the path by the repairs, the packets dropped for that are losses as well,
// and ask for more repairs.
//
// So the filter keeps what the path carried, repairs included, and the sender
// takes from it what the repairs of the last round leave. The packets
// acknowledged in a round were sent in the one before, so one ratio, measured
// when a round ends, serves both ways.

const repairMinSources = 32 // in a round, to measure the ratio

type repairShare struct {
	counts           func() (sources, repairs uint64) // sent so far; nil: not counted
	sources, repairs uint64                           // when the last round ended
	factor           float64                          // packets sent for each of data; 0: not known yet
}

// countRepairsUT measures the ratio of the round that just ended. Only a round
// that filled half the pipe says something about a download: a small request
// gets many repairs for its size.
func (b *bbrSender) countRepairsUT() {
	r := &b.h.repairs
	if r.counts == nil {
		return
	}
	sources, repairs := r.counts()
	newSources, newRepairs := sources-r.sources, repairs-r.repairs
	moved := sources < r.sources || repairs < r.repairs // another path, counted anew
	r.sources, r.repairs = sources, repairs
	if moved || newSources < repairMinSources ||
		float64(newSources)*float64(b.maxDatagramSize) < float64(b.getTargetCongestionWindow(1))/2 {
		return
	}
	factor := 1 + float64(newRepairs)/float64(newSources)
	if r.factor == 0 { // so far the filter holds data only
		if best := b.maxBandwidth.GetBest(); best > 0 {
			b.maxBandwidth.Reset(Bandwidth(float64(best)*factor), b.roundTripCount)
		}
	}
	r.factor = factor
}

// wireRateUT is the rate on the path of this rate of data.
func (b *bbrSender) wireRateUT(data Bandwidth) Bandwidth {
	if b.h.repairs.factor == 0 {
		return data
	}
	return Bandwidth(float64(data) * b.h.repairs.factor)
}

// dataRateUT is what repairs leave for data of this rate on the path.
func (b *bbrSender) dataRateUT(wire Bandwidth) Bandwidth {
	if b.h.repairs.factor == 0 {
		return wire
	}
	return Bandwidth(float64(wire) / b.h.repairs.factor)
}
