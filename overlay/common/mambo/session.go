package mambo

import "time"

// The constants of Mimic 0.7.2 with its default options.
const (
	windowScale = 12
	fullWindow  = 0x3400000
	synWindow   = 0xffff

	handshakeTimeout = 8 * time.Second

	keepaliveAfter    = 180 * time.Second
	keepaliveInterval = 10 * time.Second
	keepaliveTimeout  = 40 * time.Second // the first keepalive and 3 retries
	staleAfter        = 600 * time.Second

	backoffFirst = 5 * time.Second
	backoffSteps = 4 // 5, 10, 20, 40 s

	windowProbeInterval = 10 * time.Millisecond
)

// Our own limits.
const (
	// The original waits 2 s. A SYN or its answer is lost as often as any other
	// packet, and somebody waits for a path that opens. The pause doubles up to
	// handshakeRetryMax. One below the round trip costs a segment and no more:
	// the original answers each SYN before our ACK, and none follows the ACK.
	handshakeRetry    = 300 * time.Millisecond
	handshakeRetryMax = time.Second

	maxHeld      = 64
	maxHeldBytes = 96 << 10
	// A held datagram older than this has been retransmitted by QUIC.
	maxHeldAge = 3 * time.Second
	// A connection that lasted this long may be opened again at once.
	soundAfter = 5 * time.Second
	// An idle session is given up after this long without local traffic. It
	// outlasts the longest backoff, so asking again does not shorten one.
	idleAfter     = time.Minute
	resetInterval = 100 * time.Millisecond
)

type State uint8

const (
	Idle State = iota
	Connecting
	Accepting // both sides sent a SYN; the peer's ACK is due
	Established
)

func (s State) String() string {
	return [...]string{"idle", "connecting", "accepting", "established"}[s]
}

// Verdict is what becomes of a local datagram.
type Verdict uint8

const (
	Transmit    Verdict = iota // send it now, with the header returned
	Held                       // kept until the connection is up
	DropQueue                  // too many are held already
	DropWindow                 // the peer's window is used up
	DropBackoff                // the last attempt failed a moment ago
)

// Event is what a segment or the passing of time brought about.
type Event uint8

const (
	None    Event = iota
	Deliver       // the segment holds a datagram
	Opened        // the connection is up; send what TakeHeld returns
	Refused       // the peer's own TCP stack answered: no Mimic there
	TimedOut
	Reset
	Expired // idle for long: drop the session
)

func (e Event) String() string {
	return [...]string{
		"nothing", "datagram", "opened", "refused (no Mimic on that port?)",
		"timed out", "reset by the peer", "idle",
	}[e]
}

type held struct {
	at   time.Duration
	data []byte
}

// Session is the state of one connection, seen from the side that opens it.
// It performs no I/O and reads no clock: now is any clock that keeps running
// while the machine sleeps. It is not safe for concurrent use.
//
// Control segments to send collect in Controls; they go out before the
// datagram of the same call.
type Session struct {
	mss  uint16
	rand func() uint32

	state      State
	first      uint32 // sequence number of our SYN
	seq, ack   uint32
	window     int64 // what is left of the window we advertised
	peerWindow int64
	peerScale  uint8

	startedAt time.Duration // of the attempt, then of the connection
	synAt     time.Duration // last SYN sent
	synPause  time.Duration // until the next one
	resent    bool          // a reset has already triggered one more SYN
	localAt   time.Duration // last local datagram
	recvAt    time.Duration // last segment from the peer
	activeAt  time.Duration // the same, without keepalives
	keepalive bool          // unanswered ones are out
	aliveAt   time.Duration // the first of them
	againAt   time.Duration // the last of them
	probed    bool          // a window probe is out
	probedAt  time.Duration
	resetAt   time.Duration // last RST sent while idle

	failures int
	retryAt  time.Duration

	held      []held
	heldBytes int
	controls  []Control

	meter *localMeter // nil if off
}

func NewSession(now time.Duration, mss uint16, rand func() uint32) *Session {
	return &Session{mss: mss, rand: rand, localAt: now, resetAt: now - resetInterval}
}

func (s *Session) State() State { return s.state }

// Age is the time since the current attempt or connection began.
func (s *Session) Age(now time.Duration) time.Duration { return now - s.startedAt }

// Pause is how long datagrams will be dropped because the last connection did
// not last.
func (s *Session) Pause(now time.Duration) time.Duration {
	if s.state != Idle {
		return 0
	}
	return max(s.retryAt-now, 0)
}

// Controls returns the control segments to send and forgets them. The slice
// is valid until the next call of another method.
func (s *Session) Controls() []Control {
	controls := s.controls
	s.controls = s.controls[:0]
	return controls
}

func (s *Session) control(flags uint8, seq, ack uint32, window int64) {
	field := uint16(min(window, 0xffff))
	if flags&SYN == 0 {
		field = uint16(window >> windowScale)
	}
	c := Control{Header: Header{Seq: seq, Ack: ack, Flags: flags, Window: field}}
	if flags&SYN != 0 {
		c.MSS = s.mss
	}
	s.controls = append(s.controls, c)
}

func (s *Session) acknowledge() { s.control(ACK, s.seq, s.ack, s.window) }

func (s *Session) sendSYN(now time.Duration) {
	s.synAt = now
	s.control(SYN, s.first, 0, synWindow)
}

// Outbound decides on a local datagram.
func (s *Session) Outbound(now time.Duration, datagram []byte) (Header, Verdict) {
	s.localAt = now
	switch s.state {
	case Idle:
		if now < s.retryAt {
			return Header{}, DropBackoff
		}
		s.connect(now)
		return Header{}, s.hold(now, datagram)
	case Connecting, Accepting:
		return Header{}, s.hold(now, datagram)
	}
	n := int64(len(datagram))
	if s.peerWindow < fullWindow/2 {
		// Ask for an update well before the window is used up. When it is,
		// drop: firewalls that track windows would, and the peer expects it.
		critical := s.peerWindow < n
		if !s.probed || now-s.probedAt >= windowProbeInterval {
			seq := s.seq
			if critical && s.probed {
				seq--
			} else {
				s.seq++
			}
			s.controls = append(s.controls, Control{
				Header: Header{Seq: seq, Ack: s.ack, Flags: ACK, Window: uint16(s.window >> windowScale)},
				Probe:  true,
			})
			s.probed, s.probedAt = true, now
		}
		if critical {
			return Header{}, DropWindow
		}
	}
	s.peerWindow -= n
	h := Header{Seq: s.seq, Ack: s.ack, Window: uint16(s.window >> windowScale)}
	s.seq += uint32(n)
	return h, Transmit
}

// hold keeps a datagram that came before the session could be opened.
func (s *Session) hold(now time.Duration, datagram []byte) Verdict {
	s.dropOld(now)
	if len(s.held) >= maxHeld || s.heldBytes+len(datagram) > maxHeldBytes {
		return DropQueue
	}
	s.held = append(s.held, held{now, append([]byte(nil), datagram...)})
	s.heldBytes += len(datagram)
	return Held
}

func (s *Session) dropOld(now time.Duration) {
	old := 0
	for old < len(s.held) && now-s.held[old].at > maxHeldAge {
		s.meter.waitedTooLong(len(s.held[old].data))
		s.heldBytes -= len(s.held[old].data)
		old++
	}
	s.held = s.held[old:]
}

// Connect opens the connection if a datagram waits for it.
func (s *Session) Connect(now time.Duration) {
	if s.state == Idle && len(s.held) > 0 && now >= s.retryAt {
		s.connect(now)
	}
}

func (s *Session) connect(now time.Duration) {
	s.state = Connecting
	s.first = s.rand()
	s.seq = s.first + 1
	s.ack = 0
	s.window = synWindow
	s.startedAt, s.recvAt, s.activeAt = now, now, now
	s.resent, s.keepalive, s.probed = false, false, false
	s.synPause = handshakeRetry
	s.sendSYN(now)
}

// TakeHeld returns the datagrams that waited for the connection, once, in
// order and without those that waited too long.
func (s *Session) TakeHeld(now time.Duration) [][]byte {
	s.dropOld(now)
	datagrams := make([][]byte, len(s.held))
	for i, h := range s.held {
		datagrams[i] = h.data
	}
	s.held, s.heldBytes = nil, 0
	return datagrams
}

// Inbound handles a segment of the peer.
func (s *Session) Inbound(now time.Duration, seg *Segment) Event {
	if seg.Flags&(RST|FIN) != 0 {
		return s.inboundReset(now, seg)
	}
	if s.state == Idle {
		// Left over from a connection we gave up, or the peer opening one of
		// its own: only this side opens. A reset frees its state for our SYN.
		if now-s.resetAt >= resetInterval {
			s.resetAt = now
			s.control(RST, seg.Ack, 0, 0)
		}
		return None
	}
	n := uint32(seg.Len())
	if s.state != Connecting {
		s.recvAt = now
	}

	switch s.state {
	case Connecting:
		if seg.Flags&SYN == 0 || seg.Flags&ACK != 0 && seg.Ack != s.seq {
			return None // from the connection before this one
		}
		s.recvAt, s.activeAt = now, now
		s.ack = seg.Seq + n + 1
		s.peerWindow = int64(seg.Window) // never scaled on a SYN
		s.peerScale = seg.WindowScale
		s.window = fullWindow
		s.acknowledge()
		if seg.Flags&ACK == 0 {
			s.state = Accepting
			return None
		}
		return s.open(now)

	case Accepting:
		if seg.Flags&SYN != 0 {
			s.acknowledge()
			return None
		}
		// As in the original, the segment that completes the handshake is
		// taken for a bare ACK, even if a datagram overtook the ACK.
		s.updateWindow(seg)
		return s.open(now)
	}

	// Established
	awaited := s.keepalive
	s.keepalive = false
	if seg.Flags&SYN != 0 {
		if seg.Flags&ACK != 0 && seg.Ack == s.first+1 {
			// A late answer to a repeated SYN. The original resets here.
			if int32(seg.Seq+1-s.ack) > 0 {
				s.ack = seg.Seq + 1
			}
			s.acknowledge()
			return None
		}
		s.control(RST, s.seq, 0, 0)
		return s.lost(now, Reset)
	}
	s.updateWindow(seg)
	push := seg.Flags&PSH != 0
	switch {
	case n < 2 && seg.Seq == s.ack-1:
		s.acknowledge() // a keepalive
		return None
	case n == 0 && awaited:
		return None // the answer to ours
	case n == 1 && !push:
		s.activeAt = now
		s.advance(seg.Seq + 1)
		s.window = fullWindow
		s.acknowledge() // a window probe
		return None
	case n == 0 && !push:
		s.activeAt = now
		return None // a window update
	}
	s.activeAt = now
	s.advance(seg.Seq + n)
	// A random threshold, so that updates do not come at a fixed interval.
	if int64(s.rand()%(fullWindow/4))+fullWindow/4 >= s.window {
		s.window = fullWindow
		s.acknowledge()
	}
	s.window -= int64(n)
	return Deliver
}

func (s *Session) inboundReset(now time.Duration, seg *Segment) Event {
	switch s.state {
	case Idle:
		return None
	case Connecting:
		if seg.Flags&ACK != 0 && seg.Ack == s.seq {
			return s.lost(now, Refused)
		}
		// Mimic does not acknowledge in a reset. This one answers a segment
		// from before our SYN, or the SYN itself if the peer still held the
		// connection before. In that case it is ready now: ask once more.
		if !s.resent {
			s.resent = true
			s.sendSYN(now)
		}
		return None
	}
	if seg.Flags&RST == 0 {
		s.control(RST, seg.Ack, 0, 0)
	}
	return s.lost(now, Reset)
}

func (s *Session) open(now time.Duration) Event {
	s.state = Established
	s.startedAt, s.activeAt = now, now
	return Opened
}

func (s *Session) advance(next uint32) {
	if int32(next-s.ack) > 0 {
		s.ack = next
	}
}

// updateWindow takes over the window of the newest segment.
func (s *Session) updateWindow(seg *Segment) {
	if int32(seg.Seq-s.ack) >= 0 {
		s.peerWindow = int64(seg.Window) << s.peerScale
		s.probed = false
	}
}

// lost returns to idle. A connection that never came up, or not for long,
// may only be tried again after a pause.
func (s *Session) lost(now time.Duration, event Event) Event {
	if s.state == Established && now-s.startedAt >= soundAfter {
		s.failures, s.retryAt = 0, 0
	} else {
		s.retryAt = now + backoffFirst<<s.failures
		s.failures = min(s.failures+1, backoffSteps-1)
	}
	s.state = Idle
	s.meter.abandon(s.held)
	s.held, s.heldBytes = nil, 0
	return event
}

// Tick handles what is due. Call it at least once a second.
func (s *Session) Tick(now time.Duration) Event {
	switch s.state {
	case Idle:
		if now-s.localAt >= idleAfter {
			return Expired
		}
	case Connecting, Accepting:
		if now-s.startedAt >= handshakeTimeout {
			s.control(RST, s.seq, 0, 0)
			return s.lost(now, TimedOut)
		}
		if s.state == Connecting && now-s.synAt >= s.synPause {
			s.synPause = min(2*s.synPause, handshakeRetryMax)
			s.sendSYN(now)
		}
	case Established:
		switch {
		case now-s.activeAt >= staleAfter:
			s.control(RST, s.seq, 0, 0)
			s.lost(now, Expired)
			return Expired
		case s.keepalive && now-s.aliveAt >= keepaliveTimeout:
			s.control(RST, s.seq, 0, 0)
			return s.lost(now, TimedOut)
		case s.keepalive && now-s.againAt >= keepaliveInterval:
			s.againAt = now
			s.control(ACK, s.seq-1, s.ack, s.window)
		case !s.keepalive && now-s.recvAt >= keepaliveAfter:
			s.keepalive, s.aliveAt, s.againAt = true, now, now
			s.control(ACK, s.seq-1, s.ack, s.window)
		}
	}
	return None
}

// Restart drops the connection but not the session, after the machine has
// slept: the peer or a NAT may have forgotten it. The next datagram opens a
// new one at once.
func (s *Session) Restart(now time.Duration) {
	s.Close()
	s.failures, s.retryAt = 0, 0
	s.localAt = now
}

// Close tells the peer, if it knows of a connection, and returns to idle.
func (s *Session) Close() {
	if s.state != Idle {
		s.control(RST, s.seq, 0, 0)
	}
	s.state = Idle
	s.meter.abandon(s.held)
	s.held, s.heldBytes = nil, 0
}
