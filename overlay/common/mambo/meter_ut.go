package mambo

import (
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// Write reports success for datagrams it drops, as a UDP socket does, so the
// protocol above takes each of them for a loss on the way. localMeter tells
// the two apart: it counts what becomes of every datagram between Write and
// link.send. At any moment
//
//	req = submit + pending + mtu + full + window + backoff + expired + abandoned + senderr
//
// in datagrams and in payload bytes. It is off unless the environment says
// otherwise when the connection is made; then all methods take nil.
type localMeter struct {
	id          uint64
	start, next time.Duration
	// Under Conn.access. A datagram that waited for the connection is counted
	// where it ends up, not when it is let go.
	requested, submitted, mtu, queue, window, backoff, expired, abandoned, failed localCount
	control, controlFailed                                                        uint64
	// The receive loop counts some of these outside Conn.access.
	arrived [rxKinds]atomic.Uint64
}

const (
	meterEnv      = "SING_BOX_MAMBO_METER"
	meterInterval = 5 * time.Second
)

// What becomes of an incoming segment, or of each part the system had merged.
const (
	rxQueued = iota // waits for Read
	rxFull          // the queue for Read is full
	rxMerged        // several datagrams, their bounds lost
	rxInvalid
	rxKinds
)

var meterID atomic.Uint64

type localCount struct{ packets, bytes uint64 }

func (v *localCount) add(n int)     { v.packets++; v.bytes += uint64(n) }
func (v localCount) String() string { return fmt.Sprintf("%d/%d", v.packets, v.bytes) }

func newMeter(now time.Duration) *localMeter {
	if os.Getenv(meterEnv) != "1" {
		return nil
	}
	return &localMeter{id: meterID.Add(1), start: now, next: now + meterInterval}
}

func (m *localMeter) write(n int) {
	if m != nil {
		m.requested.add(n)
	}
}

func (m *localMeter) tooLong(n int) {
	if m != nil {
		m.mtu.add(n)
	}
}

func (m *localMeter) decided(verdict Verdict, n int) {
	if m == nil {
		return
	}
	switch verdict {
	case DropQueue:
		m.queue.add(n)
	case DropWindow:
		m.window.add(n)
	case DropBackoff:
		m.backoff.add(n)
	}
}

func (m *localMeter) sent(n int, err error) {
	switch {
	case m == nil:
	case err == nil:
		m.submitted.add(n)
	default:
		m.failed.add(n)
	}
}

func (m *localMeter) sentControl(err error) {
	switch {
	case m == nil:
	case err == nil:
		m.control++
	default:
		m.controlFailed++
	}
}

func (m *localMeter) waitedTooLong(n int) {
	if m != nil {
		m.expired.add(n)
	}
}

func (m *localMeter) abandon(waiting []held) {
	if m == nil {
		return
	}
	for _, h := range waiting {
		m.abandoned.add(len(h.data))
	}
}

func (m *localMeter) receive(kind int) {
	if m != nil {
		m.arrived[kind].Add(1)
	}
}

// meterLine returns the counts since the connection was made, or "" if none
// are due. Call it with access held, and log it without.
func (c *Conn) meterLine(now time.Duration, final bool) string {
	m, s := c.meter, c.session
	if m == nil || !final && now < m.next {
		return ""
	}
	m.next = now + meterInterval
	var b strings.Builder
	fmt.Fprintf(&b, "mambo_meter v=1 id=%d port=%d age_ms=%d final=%t", m.id, c.flow.Local.Port(), (now - m.start).Milliseconds(), final)
	fmt.Fprintf(&b, " req=%v submit=%v pending=%d/%d mtu=%v full=%v window=%v backoff=%v expired=%v abandoned=%v senderr=%v",
		m.requested, m.submitted, len(s.held), s.heldBytes, m.mtu, m.queue, m.window, m.backoff, m.expired, m.abandoned, m.failed)
	fmt.Fprintf(&b, " ctrl_ok=%d ctrl_err=%d rx_enq=%d rx_full=%d rx_merge=%d rx_bad=%d", m.control, m.controlFailed,
		m.arrived[rxQueued].Load(), m.arrived[rxFull].Load(), m.arrived[rxMerged].Load(), m.arrived[rxInvalid].Load())
	return b.String()
}
