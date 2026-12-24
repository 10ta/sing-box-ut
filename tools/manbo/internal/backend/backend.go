// Package backend owns what manbo needs from the system for one connection:
// a local TCP port nobody else uses, sending and receiving segments on it,
// and keeping the system's own TCP stack from answering. It knows nothing of
// the state of a connection.
package backend

import (
	"errors"
	"net/netip"
	"time"
)

type Options struct {
	// Remote is the only endpoint a backend ever talks to.
	Remote netip.AddrPort
	// Interface restricts traffic to one interface ("" = as routed).
	Interface string
	// Mark is the routing mark of outgoing packets (Linux, Android).
	Mark uint32
	// WinDivertDir holds WinDivert.dll and WinDivert64.sys (Windows).
	WinDivertDir string
}

// Backend opens connections to one remote endpoint.
type Backend interface {
	// Open reserves a port and starts to receive on it. It sends nothing.
	Open() (Conn, error)
	// Route returns the address packets to the remote leave from now.
	Route() (netip.Addr, error)
	// Now is a clock that keeps running while the machine sleeps.
	Now() time.Duration
	Close() error
}

// Conn is one reserved port. Send and Recv may run at the same time as each
// other, but neither may run after or during Release.
type Conn interface {
	Local() netip.AddrPort
	// MTU is that of the path, as far as the system knows it.
	MTU() int
	// Send sends the TCP segment at frame[mimic.Headroom:]. It does not block
	// and may write to the headroom.
	Send(frame []byte) error
	// Recv waits for a segment and reads it into buf.
	Recv(buf []byte) (Received, error)
	// Close stops Recv. The port stays reserved.
	Close() error
	// Release frees the port and everything else.
	Release() error
}

// BufferSize is the size of the buffer Recv needs: the largest IP packet and
// what comes before it.
const BufferSize = 64<<10 + 256

type Received struct {
	// TCP is the segment, headers included.
	TCP []byte
	// SegmentSize is the payload length of each segment but the last if the
	// system has merged several into this one, 0 otherwise.
	SegmentSize int
	// Verified says that the system vouches for the checksum.
	Verified bool
}

var (
	ErrUnsupported = errors.New("not supported on this platform")
	// ErrTooBig means that a segment does not fit the path MTU.
	ErrTooBig = errors.New("segment exceeds the path MTU")
	// ErrTransient wraps an error after which Recv can be called again.
	ErrTransient = errors.New("receive error")
)

// Check is one line of the report of "manbo check".
type Check struct {
	Name   string
	Err    error
	Detail string
}
