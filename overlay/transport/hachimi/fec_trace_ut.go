package hachimi

import (
	"fmt"
	"net"
	"sync/atomic"
	"time"
)

// UDP payload bytes, including Meow and piggybacked reports. Each socket
// (server: each peer address) has its own totals. Never count rebuilt data
// as a second arrival. By wire type; a source or repair is one of either kind.
type fecBytes [fecArrivalFrame + 1]atomic.Uint64

func (b *fecBytes) add(tag byte, n int) {
	if kind := fecKind(tag); kind >= fecSourceFrame && kind <= fecArrivalFrame {
		b[kind].Add(uint64(n))
	}
}

func (s *FECStats) wrote(tag byte, size, n int, err error) {
	if err != nil || n != size {
		s.writeErrors.Add(1)
		return
	}
	s.tx.add(tag, n)
}

type fecByteSample struct{ source, repair, plain, tally uint64 }

func (b *fecBytes) sample() fecByteSample {
	return fecByteSample{
		source: b[fecSourceFrame].Load() + b[fecWindowSource].Load(),
		repair: b[fecRepairFrame].Load() + b[fecWindowRepair].Load(),
		plain:  b[fecPlainFrame].Load(),
		tally:  b[fecTallyFrame].Load() + b[fecArrivalFrame].Load(),
	}
}

func (b fecByteSample) String() string {
	return fmt.Sprintf("%d/%d/%d/%d", b.source, b.repair, b.plain, b.tally)
}

func (b fecByteSample) since(old fecByteSample) fecByteSample {
	return fecByteSample{b.source - old.source, b.repair - old.repair, b.plain - old.plain, b.tally - old.tally}
}

func (b fecByteSample) plus(other fecByteSample) fecByteSample {
	return fecByteSample{b.source + other.source, b.repair + other.repair, b.plain + other.plain, b.tally + other.tally}
}

func (t fecTally) since(old fecTally) fecTally {
	if t.arrived < old.arrived {
		return t // the peer counts from the start again
	}
	for i, v := range old.fields() {
		*t.fields()[i] -= *v
	}
	return t
}

func (t fecTally) plus(other fecTally) fecTally {
	for i, v := range other.fields() {
		*t.fields()[i] += *v
	}
	return t
}

// show publishes the counters of what arrives, for the trace of this end.
func (r *fecReceiver) show(now time.Time) {
	if r.stats.trace && now.Sub(r.shown) >= fecShowEvery {
		r.shown = now
		t := r.tally()
		r.stats.received.Store(&t)
	}
}

const fecShowEvery = 200 * time.Millisecond

// A new marker on every switch, even when returning to a previous socket.
// The client has the live rebuild count; the server's peer tally can lag.
type fecTracePath struct {
	stats   *FECStats
	local   net.Addr
	lastLog atomic.Int64
}

func (w *connWatch) tracePath(conn any) {
	if w == nil {
		return
	}
	if c, ok := conn.(*fecClientConn); ok && c.stats.trace {
		w.fecPath.Store(&fecTracePath{stats: &c.stats, local: c.LocalAddr()})
	}
}

type fecDownloadTrace struct {
	path    *fecTracePath
	start   time.Time
	tx, rx  fecByteSample
	rebuilt uint64
	read    atomic.Uint64
}

func (w *connWatch) beginDownloadTrace() *fecDownloadTrace {
	if w == nil {
		return nil
	}
	path := w.fecPath.Load()
	if path == nil {
		return nil
	}
	return &fecDownloadTrace{
		path: path, start: time.Now(),
		tx: path.stats.tx.sample(), rx: path.stats.rx.sample(),
		rebuilt: path.stats.Rebuilt.Load(),
	}
}

func (d *fecDownloadTrace) line(current *fecTracePath, now time.Time) string {
	n := d.read.Load()
	if n < 64<<10 || current == nil {
		return ""
	}
	// At most one closing stream per second on this path, even under load.
	last, stamp := current.lastLog.Load(), now.UnixNano()
	if (last != 0 && stamp-last < int64(time.Second)) || !current.lastLog.CompareAndSwap(last, stamp) {
		return ""
	}
	line := fmt.Sprintf("fec_close read=%dB open=%v", n, now.Sub(d.start).Round(time.Millisecond))
	if current != d.path {
		return line + " path_changed"
	}
	s := current.stats
	return fmt.Sprintf("%s local=%v path_udp_bytes src/repair/plain/tally tx=%s rx=%s rebuilt=%d",
		line, current.local, s.tx.sample().since(d.tx), s.rx.sample().since(d.rx), s.Rebuilt.Load()-d.rebuilt)
}
