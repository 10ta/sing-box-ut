package main

import (
	"fmt"
	"sync/atomic"
	"time"
)

// gauge is a counter that keeps the highest value.
type gauge struct{ atomic.Uint64 }

func (g *gauge) max(v uint64) {
	for {
		old := g.Load()
		if v <= old || g.CompareAndSwap(old, v) {
			return
		}
	}
}

// stats counts datagrams at the local entry and segments at the outer side.
// "wire" bytes include the TCP and IP headers of data segments, not the link
// layer and not control segments.
type stats struct {
	opened, established, lost, openErrors   atomic.Uint64
	peakPaths, handshake                    gauge
	upPackets, upBytes                      atomic.Uint64
	downPackets, downBytes                  atomic.Uint64
	sentSegments, sentBytes                 atomic.Uint64
	controlsSent, controlsReceived          atomic.Uint64
	held                                    atomic.Uint64
	split                                   atomic.Uint64 // segments cut out of ones the system had merged
	dropQueue, dropWindow, dropBackoff      atomic.Uint64
	dropOversize, dropClosed, dropLimit     atomic.Uint64
	truncated, fragments, malformed, merged atomic.Uint64
	badChecksum                             atomic.Uint64
	sendErrors, recvErrors, localErrors     atomic.Uint64
}

func (s *stats) String() string {
	text := fmt.Sprintf("opened %d (peak %d), established %d (slowest %v), lost %d; "+
		"up %d datagrams %d bytes, sent %d segments %d wire bytes; down %d datagrams %d bytes; control %d out %d in, held %d, split %d",
		s.opened.Load(), s.peakPaths.Load(), s.established.Load(),
		time.Duration(s.handshake.Load()).Round(time.Millisecond), s.lost.Load(),
		s.upPackets.Load(), s.upBytes.Load(), s.sentSegments.Load(), s.sentBytes.Load(),
		s.downPackets.Load(), s.downBytes.Load(),
		s.controlsSent.Load(), s.controlsReceived.Load(), s.held.Load(), s.split.Load())
	// the rest is about trouble: name only what has happened
	for _, c := range []struct {
		name  string
		value uint64
	}{
		{"drop_queue", s.dropQueue.Load()}, {"drop_window", s.dropWindow.Load()},
		{"drop_backoff", s.dropBackoff.Load()}, {"drop_oversize", s.dropOversize.Load()},
		{"drop_closed", s.dropClosed.Load()}, {"drop_limit", s.dropLimit.Load()},
		{"truncated", s.truncated.Load()}, {"fragments", s.fragments.Load()},
		{"malformed", s.malformed.Load()}, {"merged", s.merged.Load()},
		{"bad_checksum", s.badChecksum.Load()}, {"open_errors", s.openErrors.Load()},
		{"send_errors", s.sendErrors.Load()}, {"recv_errors", s.recvErrors.Load()},
		{"local_errors", s.localErrors.Load()},
	} {
		if c.value > 0 {
			text += fmt.Sprintf(" %s=%d", c.name, c.value)
		}
	}
	return text
}
