package mambo

import (
	"errors"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sagernet/sing/common/buf"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/logger"
	"github.com/sagernet/sing/common/pipe"
)

const (
	// receiveQueue is how many datagrams wait for Read, some 20 ms at 1 Gbit/s.
	// The socket buffer of a UDP socket has the same task.
	receiveQueue = 2048
	// The system's socket buffers, the size quic-go asks for.
	socketBuffer = 8 << 20

	// How often what is due is looked for, and how much more often until the
	// connection is up, as this delays a repeated SYN. A phone wakes up for
	// each of them.
	tickInterval  = time.Second
	openingFaster = 40
	// A tick this late means that the machine has slept.
	sleepGap = 15 * time.Second
)

// ErrUnsupported is returned where a program cannot send TCP segments of its
// own: macOS, iOS, Windows on ARM64 (WinDivert has no driver signed for it).
var ErrUnsupported = errors.New("mambo: not supported on this platform")

// Options describes a connection.
type Options struct {
	Logger logger.Logger
	// Route is a UDP socket connected to the server. The connection leaves
	// from its address, through its interface and with its routing mark. It is
	// not used after Dial has returned.
	Route syscall.RawConn
	// Local is the address of that socket; the port is of no interest.
	Local netip.Addr
	// Remote is the port a Mimic guards.
	Remote netip.AddrPort
	// MTU is that of the interface.
	MTU int
}

// link is what a connection needs from the system: a local TCP port nobody
// else uses, and segments to and from it that the system's own TCP stack
// leaves alone. It knows nothing of the state of the connection.
type link interface {
	local() netip.AddrPort
	mtu() int
	// send sends the segment at frame[Headroom:]. It does not wait, and may
	// write to the headroom.
	send(frame []byte) error
	// receive calls handle for each segment until the link is closed. handle
	// may write to the segment and must not keep it.
	receive(handle func(received)) error
	// close may run at the same time as receive, but not as send.
	close() error
}

type received struct {
	// tcp is the segment, headers included.
	tcp []byte
	// segmentSize is the payload length of each segment but the last if the
	// system has merged several into this one, 0 otherwise.
	segmentSize int
	// verified says that the system vouches for the checksum.
	verified bool
}

var errTooBig = errors.New("segment exceeds the path MTU")

// Conn is a connected UDP socket, as far as its user can tell: datagrams keep
// their bounds, and may be lost. The connection opens with the first datagram
// and opens again when the server has forgotten it.
type Conn struct {
	logger logger.Logger
	link   link
	flow   *Flow
	limit  int // longest datagram
	clock  func() time.Duration

	access  sync.Mutex // of what follows, and of link.send
	session *Session
	closed  bool
	control [FrameOverhead + 16]byte
	ticker  *time.Ticker
	tick    time.Duration
	opening bool // the ticker runs faster

	established atomic.Int64 // how long the last handshake took, plus 1

	incoming     chan *buf.Buffer
	readDeadline pipe.Deadline
	done         chan struct{}
	err          error // why done is closed

	tooLong sync.Once
	merged  sync.Once
	cut     sync.Once

	meter *localMeter // nil if off
}

// Dial reserves a port and starts to receive on it. It sends nothing.
func Dial(options Options) (*Conn, error) {
	options.Local, options.Remote = options.Local.Unmap(), netip.AddrPortFrom(options.Remote.Addr().Unmap(), options.Remote.Port())
	if options.Local.Is4() != options.Remote.Addr().Is4() {
		return nil, E.New("mambo: no address of the right family for ", options.Remote)
	}
	link, err := openLink(options)
	if err != nil {
		return nil, err
	}
	return newConn(options, link, clock(), tickInterval)
}

func newConn(options Options, link link, clock func() time.Duration, tick time.Duration) (*Conn, error) {
	flow, err := NewFlow(link.local(), options.Remote)
	if err != nil {
		link.close()
		return nil, err
	}
	c := &Conn{
		logger:       options.Logger,
		link:         link,
		flow:         flow,
		limit:        flow.MaxDatagram(link.mtu()),
		clock:        clock,
		incoming:     make(chan *buf.Buffer, receiveQueue),
		readDeadline: pipe.MakeDeadline(),
		done:         make(chan struct{}),
		ticker:       time.NewTicker(tick),
		tick:         tick,
	}
	now := clock()
	c.session = NewSession(now, uint16(min(c.limit, 0xffff)), rand.Uint32)
	c.meter = newMeter(now)
	c.session.meter = c.meter
	go c.receive()
	go c.maintain(now)
	return c, nil
}

func (c *Conn) Read(p []byte) (int, error) {
	select {
	case <-c.done:
		return 0, c.err
	case <-c.readDeadline.Wait():
		return 0, os.ErrDeadlineExceeded
	default:
	}
	select {
	case datagram := <-c.incoming:
		n := copy(p, datagram.Bytes())
		datagram.Release()
		return n, nil
	case <-c.done:
		return 0, c.err
	case <-c.readDeadline.Wait():
		return 0, os.ErrDeadlineExceeded
	}
}

// Write sends one datagram. Like that of a UDP socket it does not tell of
// those that are lost, even when it knows.
func (c *Conn) Write(p []byte) (int, error) {
	frame := buf.NewSize(FrameOverhead + len(p))
	defer frame.Release()
	c.access.Lock()
	defer c.access.Unlock()
	if c.closed {
		return 0, c.err
	}
	c.meter.write(len(p))
	if len(p) > c.limit {
		c.oversize(len(p))
		return len(p), nil
	}
	c.transmit(c.clock(), frame.FreeBytes(), p)
	return len(p), nil
}

// transmit sends a datagram, or keeps it until the connection is up. frame
// has room for it.
func (c *Conn) transmit(now time.Duration, frame, datagram []byte) {
	header, verdict := c.session.Outbound(now, datagram)
	c.flush()
	c.pace()
	if verdict != Transmit {
		c.meter.decided(verdict, len(datagram))
		return
	}
	copy(frame[DatagramOffset:], datagram)
	err := c.link.send(c.flow.Encode(frame, len(datagram), header))
	if errors.Is(err, errTooBig) {
		c.oversize(len(datagram))
		return
	}
	c.meter.sent(len(datagram), err)
}

func (c *Conn) oversize(n int) {
	c.meter.tooLong(n)
	c.tooLong.Do(func() {
		c.logger.Debug("mambo: ", c.flow.Local, ": dropping a datagram of ", n, " bytes: the path takes ", c.limit)
	})
}

// flush sends the control segments the session asks for.
func (c *Conn) flush() {
	for _, control := range c.session.Controls() {
		c.meter.sentControl(c.link.send(c.flow.EncodeControl(c.control[:0], control)))
	}
}

func (c *Conn) receive() {
	err := c.link.receive(c.segment)
	if err == nil {
		err = net.ErrClosed
	}
	c.fail(E.Cause(err, "mambo: receive"))
}

func (c *Conn) segment(r received) {
	if !r.verified && !c.flow.Verify(r.tcp) {
		c.meter.receive(rxInvalid)
		return
	}
	segment, err := Parse(r.tcp)
	if err != nil {
		c.meter.receive(rxInvalid)
		return
	}
	if r.segmentSize == 0 && segment.Len() > c.limit {
		// Longer than any packet: several merged, their bounds lost.
		c.meter.receive(rxMerged)
		c.merged.Do(func() {
			c.logger.Warn("mambo: the network adapter merges incoming segments, which destroys the datagrams in them; " +
				"turn off receive segment coalescing (RSC, LRO) in its advanced settings")
		})
		return
	}
	for more := true; more; {
		var part Segment
		part, more = segment.Cut(r.segmentSize)
		if more {
			c.cut.Do(func() {
				c.logger.Debug("mambo: ", c.flow.Local, ": the system merges incoming segments; cutting them at their old bounds")
			})
		}
		c.inbound(&part)
	}
}

func (c *Conn) inbound(segment *Segment) {
	c.access.Lock()
	if c.closed {
		c.access.Unlock()
		return
	}
	now := c.clock()
	age := c.session.Age(now)
	event := c.session.Inbound(now, segment)
	c.flush()
	if event == Opened {
		for _, datagram := range c.session.TakeHeld(now) {
			c.transmit(now, make([]byte, FrameOverhead+len(datagram)), datagram)
		}
	}
	pause := c.session.Pause(now)
	c.access.Unlock()
	if event != Deliver {
		c.report(event, age, pause)
		return
	}
	data := segment.Datagram()
	datagram := buf.NewSize(len(data))
	_, _ = datagram.Write(data)
	select {
	case c.incoming <- datagram:
		c.meter.receive(rxQueued)
	default:
		c.meter.receive(rxFull)
		datagram.Release()
	}
}

// report handles all events but Deliver.
func (c *Conn) report(event Event, age, pause time.Duration) {
	switch event {
	case Opened:
		c.established.Store(int64(age) + 1)
		c.logger.Info("mambo: ", c.flow.Local, " => ", c.flow.Remote, " established in ", age.Round(time.Millisecond))
	case Refused:
		// Say so at once instead of letting the protocol above time out.
		c.fail(E.New("mambo: ", c.flow.Remote, " refused the connection: no Mimic guards that port"))
	case TimedOut:
		c.fail(E.New("mambo: no answer from ", c.flow.Remote))
	case Reset:
		c.logger.Debug("mambo: ", c.flow.Local, " => ", c.flow.Remote, " reset by the server after ", age.Round(time.Millisecond))
		if pause > 0 {
			c.logger.Info("mambo: ", c.flow.Local, " => ", c.flow.Remote, " sends nothing for ", pause.Round(time.Millisecond), ": the connection was lost too soon")
		}
	}
}

// Established returns how long the last handshake took, once there was one.
func (c *Conn) Established() (after time.Duration, ok bool) {
	after = time.Duration(c.established.Load())
	return max(after-1, 0), after != 0
}

// pace sets the ticker to what the state needs.
func (c *Conn) pace() {
	opening := c.session.State() == Connecting
	if opening == c.opening {
		return
	}
	c.opening = opening
	if opening {
		c.ticker.Reset(c.tick / openingFaster)
	} else {
		c.ticker.Reset(c.tick)
	}
}

// maintain does what is due. last is when the connection was made: read here,
// the clock would hide a sleep from before this goroutine first ran.
func (c *Conn) maintain(last time.Duration) {
	defer c.ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-c.ticker.C:
		}
		c.access.Lock()
		if c.closed {
			c.access.Unlock()
			return
		}
		now := c.clock()
		slept := now - last
		if slept > sleepGap {
			// The server or a NAT may have forgotten the connection.
			c.session.Restart(now)
		}
		last = now
		age := c.session.Age(now)
		event := c.session.Tick(now)
		c.flush()
		c.pace()
		pause := c.session.Pause(now)
		counts := c.meterLine(now, false)
		c.access.Unlock()
		if counts != "" {
			c.logger.Info(counts)
		}
		if slept > sleepGap {
			c.logger.Debug("mambo: ", c.flow.Local, " => ", c.flow.Remote, " starts again after a sleep of ", slept.Round(time.Second))
		}
		c.report(event, age, pause)
	}
}

// fail closes the connection for a reason. Only the first one counts.
func (c *Conn) fail(reason error) {
	c.access.Lock()
	if c.closed {
		c.access.Unlock()
		return
	}
	c.closed, c.err = true, reason
	c.session.Close()
	c.flush()
	_ = c.link.close()
	close(c.done)
	counts := c.meterLine(c.clock(), true)
	c.access.Unlock()
	if counts != "" {
		c.logger.Info(counts) // before Close returns: the program may end then
	}
}

func (c *Conn) Close() error {
	c.fail(net.ErrClosed)
	return nil
}

// LocalAddr returns the outer endpoint, which is what the server sees unless
// a NAT is on the way.
func (c *Conn) LocalAddr() net.Addr  { return net.UDPAddrFromAddrPort(c.flow.Local) }
func (c *Conn) RemoteAddr() net.Addr { return net.UDPAddrFromAddrPort(c.flow.Remote) }

func (c *Conn) SetDeadline(t time.Time) error { return c.SetReadDeadline(t) }

func (c *Conn) SetReadDeadline(t time.Time) error {
	c.readDeadline.Set(t)
	return nil
}

// SetWriteDeadline does nothing: Write never waits.
func (c *Conn) SetWriteDeadline(time.Time) error { return nil }
