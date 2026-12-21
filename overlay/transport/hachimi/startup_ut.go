package hachimi

import "github.com/sagernet/quic-go"

// Both queues use quic-go's default urgency. When both have data, the
// framer alternates between them instead of draining all new streams first.
// Established streams keep their incremental round robin. Limit the other
// queue (ordered by stream ID) to a prefix per stream, including headers.
const startupBytes = 4 << 10

type streamStartup struct{ remaining int }

func (s *streamStartup) init(stream *quic.Stream, enabled bool) {
	if enabled {
		s.remaining = startupBytes
		stream.SetPriority(3, false)
	}
}

// Called under the stream's write lock. Charge before handing bytes to QUIC:
// a single Write may block for seconds. Move the entire crossing write into
// round robin rather than splitting it or changing partial-write semantics.
func (s *streamStartup) beforeWrite(stream *quic.Stream, n int) {
	if s.remaining == 0 {
		return
	}
	if n >= s.remaining {
		s.remaining = 0
		stream.SetPriority(3, true)
		return
	}
	s.remaining -= n
}
