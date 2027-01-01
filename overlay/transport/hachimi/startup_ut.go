package hachimi

import "github.com/sagernet/quic-go"

// Both queues use quic-go's default urgency. When both have data, the
// framer alternates between them instead of draining all new streams first.
// Established streams keep their incremental round robin. Limit the other
// queue (ordered by stream ID) to a prefix per stream, including headers.
//
// The prefix holds a small page. A page arrives as one write: with a prefix of
// 4 KiB, and the write that crosses it waiting for its turn as a whole, no page
// was ever ahead. Beside eight downloads over 50 Mbit/s and 100 ms, 30 KiB took
// 155 ms so and 117 ms with this prefix; the downloads stayed as fast.
const startupBytes = 32 << 10

type streamStartup struct {
	remaining int
	over      bool // in round robin, or never ahead
}

func (s *streamStartup) init(stream *quic.Stream, enabled bool) {
	s.over = !enabled
	if enabled {
		s.remaining = startupBytes
		stream.SetPriority(3, false)
	}
}

// Called under the stream's write lock. Charge before handing bytes to QUIC:
// a single Write may block for seconds. A write beyond the prefix comes here in
// two parts, see ahead: the stream joins the round robin with the first write
// after the prefix, when QUIC has taken what was ahead.
func (s *streamStartup) beforeWrite(stream *quic.Stream, n int) {
	switch {
	case s.remaining > 0:
		s.remaining -= n
	case !s.over:
		s.over = true
		stream.SetPriority(3, true)
	}
}

// ahead is how much of a write of n bytes goes first, as a write of its own; 0:
// the write stays whole.
func (s *streamStartup) ahead(n int) int {
	if n > s.remaining {
		return s.remaining
	}
	return 0
}
