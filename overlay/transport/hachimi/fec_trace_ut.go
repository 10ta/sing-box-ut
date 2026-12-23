package hachimi

import (
	"fmt"
	"net"
	"sync/atomic"
	"time"
)

// UDP payload bytes, including Meow and piggybacked reports. Each socket
// (server: each peer address) has its own totals. Never count rebuilt data
// as a second arrival. Source, repair, plain and tally are wire types 1..4;
// reports on short generations count as tallies.
type fecBytes [fecTallyFrame + 1]atomic.Uint64

func (b *fecBytes) add(tag byte, n int) {
	kind := tag &^ fecReportFlag
	if kind == fecShortFrame {
		kind = fecTallyFrame
	}
	if kind >= fecSourceFrame && kind <= fecTallyFrame {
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
	return fecByteSample{b[fecSourceFrame].Load(), b[fecRepairFrame].Load(), b[fecPlainFrame].Load(), b[fecTallyFrame].Load()}
}

func (b fecByteSample) String() string {
	return fmt.Sprintf("%d/%d/%d/%d", b.source, b.repair, b.plain, b.tally)
}

func (b fecByteSample) since(old fecByteSample) fecByteSample {
	return fecByteSample{b.source - old.source, b.repair - old.repair, b.plain - old.plain, b.tally - old.tally}
}

// The normal QUIC trace misses short downloads. Accumulate across ticks,
// not paths. Only the trace goroutine reads or writes this cursor.
type fecTraceCursor struct {
	path           *FECStats
	source, errors uint64
}

func (c *fecTraceCursor) line(conn *fecServerConn, remote net.Addr, regular bool) string {
	if conn == nil || remote == nil {
		return ""
	}
	s, ok := conn.PeerStats(remote)
	if !ok {
		return ""
	}
	if c.path != s {
		*c = fecTraceCursor{path: s}
	}
	tx, rx := s.tx.sample(), s.rx.sample()
	source, failed := tx.source+rx.source, s.writeErrors.Load()
	if !regular && source-c.source < 32<<10 && failed == c.errors {
		return ""
	}
	c.source, c.errors = source, failed
	return fmt.Sprintf("%s; udp_bytes src/repair/plain/tally tx=%s rx=%s write_errors=%d", s.String(), tx, rx, failed)
}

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
