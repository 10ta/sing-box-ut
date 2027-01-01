package hachimi

import (
	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
)

// Both queues use quic-go's default urgency. When both have data, the
// framer alternates between them instead of draining all new streams first.
// Established streams keep their incremental round robin. Limit the other
// queue (ordered by stream ID) to a prefix per stream, including headers.
const startupBytes = 4 << 10

type streamStartup struct {
	remaining int
	split     bool // Options.StartupBytes
	ended     bool // with split: it waits for its turn
}

func (s *streamStartup) init(stream *quic.Stream, options congestion.Options) {
	if options.StreamStartup {
		s.remaining = startupBytes
		if options.StartupBytes > 0 {
			s.remaining, s.split = options.StartupBytes, true
		}
		stream.SetPriority(3, false)
	}
}

// Called under the stream's write lock. Charge before handing bytes to QUIC:
// a single Write may block for seconds. Move the entire crossing write into
// round robin rather than splitting it or changing partial-write semantics.
func (s *streamStartup) beforeWrite(stream *quic.Stream, n int) {
	if s.split {
		if s.remaining > 0 {
			s.remaining -= n
		} else if !s.ended {
			s.ended = true
			stream.SetPriority(3, true)
		}
		return
	}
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

// ahead is how much of a write of n bytes has to be a write of its own, 0 for
// none of it.
func (s *streamStartup) ahead(n int) int {
	if s.split && n > s.remaining {
		return s.remaining
	}
	return 0
}
