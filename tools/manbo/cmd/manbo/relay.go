package main

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/10ta/sing-box-ut/tools/manbo/internal/backend"
	"github.com/10ta/sing-box-ut/tools/manbo/internal/mimic"
)

const (
	// Hachimi uses 1 to 4 paths a connection and may replace a candidate every
	// 10 s for a while. Paths it dropped linger here until they are idle.
	maxPaths = 256
	// evictAfter is how long a path must have been silent before it may give
	// way to a new one when there are maxPaths.
	evictAfter = 30 * time.Second
	// quarantine keeps the port of a closed path reserved, so that a late
	// segment of the peer cannot meet a new path on the same port.
	quarantine    = time.Minute
	maxQuarantine = 256
	openRetry     = time.Second
	routeInterval = 5 * time.Second
	statsInterval = 5 * time.Second
	// a gap between two ticks longer than this means the machine has slept
	sleepGap = 30 * time.Second
)

// relay maps each local UDP source to a connection of its own. That is the
// whole idea: to Hachimi every source port is a path, so nothing may be
// shared between them, not even a wait.
type relay struct {
	backend  backend.Backend
	remote   netip.AddrPort
	local    *net.UDPConn
	logf     func(format string, args ...any)
	verbose  bool
	interval time.Duration // of ticks
	stats    stats

	mu     sync.Mutex
	paths  map[netip.AddrPort]*path
	parked []parked
	nextID uint64
	closed bool
	wake   chan struct{}
	done   chan struct{}
	tasks  sync.WaitGroup
}

type parked struct {
	conn backend.Conn
	at   time.Duration
}

func newRelay(b backend.Backend, remote netip.AddrPort, local *net.UDPConn, logf func(string, ...any), verbose bool) *relay {
	return &relay{
		backend: b, remote: remote, local: local, logf: logf, verbose: verbose,
		interval: time.Second,
		paths:    make(map[netip.AddrPort]*path),
		wake:     make(chan struct{}, 1),
		done:     make(chan struct{}),
	}
}

func (r *relay) debugf(format string, args ...any) {
	if r.verbose {
		r.logf(format, args...)
	}
}

// run forwards until close.
func (r *relay) run() error {
	r.tasks.Add(1)
	go r.maintain()
	buf := make([]byte, mimic.FrameOverhead+64<<10)
	for {
		n, src, err := r.local.ReadFromUDPAddrPort(buf[mimic.DatagramOffset : mimic.DatagramOffset+64<<10])
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			var netErr net.Error
			if errors.As(err, &netErr) && !r.isClosed() {
				// Windows reports a local port that has closed this way
				r.stats.localErrors.Add(1)
				time.Sleep(time.Millisecond)
				continue
			}
			return err
		}
		r.stats.upPackets.Add(1)
		r.stats.upBytes.Add(uint64(n))
		if p := r.pathOf(src); p != nil {
			p.send(buf, n)
		} else {
			r.stats.dropLimit.Add(1)
		}
	}
}

func (r *relay) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

func (r *relay) pathOf(src netip.AddrPort) *path {
	now := r.backend.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if p := r.paths[src]; p != nil {
		return p
	}
	if r.closed || len(r.paths) >= maxPaths && !r.evict(now) {
		return nil
	}
	r.nextID++
	p := &path{relay: r, id: r.nextID, src: src, openedAt: now}
	p.used.Store(int64(now))
	r.paths[src] = p
	r.stats.opened.Add(1)
	r.stats.peakPaths.max(uint64(len(r.paths)))
	r.tasks.Add(1)
	go p.open()
	select {
	case r.wake <- struct{}{}:
	default:
	}
	return p
}

// evict closes the path that has been silent for the longest time.
func (r *relay) evict(now time.Duration) bool {
	var oldest *path
	for _, p := range r.paths {
		if oldest == nil || p.used.Load() < oldest.used.Load() {
			oldest = p
		}
	}
	if oldest == nil || now-time.Duration(oldest.used.Load()) < evictAfter {
		return false
	}
	delete(r.paths, oldest.src)
	r.tasks.Add(1)
	go func() {
		defer r.tasks.Done()
		oldest.close("making room")
	}()
	return true
}

func (r *relay) remove(p *path, reason string) {
	r.mu.Lock()
	if r.paths[p.src] == p {
		delete(r.paths, p.src)
	}
	r.mu.Unlock()
	p.close(reason)
}

// park keeps the port of a closed path for a while.
func (r *relay) park(conn backend.Conn) {
	var release []backend.Conn
	r.mu.Lock()
	r.parked = append(r.parked, parked{conn, r.backend.Now()})
	if !r.closed { // else close releases it, once nothing uses it any more
		release = r.unpark(quarantine, maxQuarantine)
	}
	r.mu.Unlock()
	r.release(release)
}

// unpark takes out what has been parked for age or exceeds limit.
func (r *relay) unpark(age time.Duration, limit int) (conns []backend.Conn) {
	now := r.backend.Now()
	for len(r.parked) > 0 && (len(r.parked) > limit || now-r.parked[0].at >= age) {
		conns = append(conns, r.parked[0].conn)
		r.parked[0] = parked{}
		r.parked = r.parked[1:]
	}
	return conns
}

func (r *relay) release(conns []backend.Conn) {
	for _, conn := range conns {
		if err := conn.Release(); err != nil {
			r.logf("release %v: %v", conn.Local(), err)
		}
	}
}

// maintain runs the timers of all paths. Without any it sleeps.
func (r *relay) maintain() {
	defer r.tasks.Done()
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	last := r.backend.Now()
	routeAt, statsAt := last+routeInterval, last+statsInterval
	for {
		select {
		case <-r.done:
			return
		case <-ticker.C:
		}
		now := r.backend.Now()
		r.mu.Lock()
		paths := make([]*path, 0, len(r.paths))
		for _, p := range r.paths {
			paths = append(paths, p)
		}
		conns := r.unpark(quarantine, maxQuarantine)
		idle := len(r.paths) == 0 && len(r.parked) == 0
		r.mu.Unlock()
		r.release(conns)

		slept := now-last > max(sleepGap, 3*r.interval)
		last = now
		var route netip.Addr
		if len(paths) > 0 && now >= routeAt {
			routeAt = now + routeInterval
			if addr, err := r.backend.Route(); err == nil {
				route = addr
			}
		}
		for _, p := range paths {
			p.tick(now, slept, route)
		}
		if slept {
			r.logf("the clock jumped: connections have started over")
		}
		if r.verbose && now >= statsAt && len(paths) > 0 {
			statsAt = now + statsInterval
			r.logf("%s", r.summary())
		}
		if idle {
			ticker.Stop()
			select {
			case <-r.done:
				return
			case <-r.wake:
			}
			last = r.backend.Now()
			ticker.Reset(r.interval)
		}
	}
}

// close ends all connections and gives back everything.
func (r *relay) close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	paths := r.paths
	r.paths = make(map[netip.AddrPort]*path)
	r.mu.Unlock()
	close(r.done)
	_ = r.local.Close()
	for _, p := range paths {
		p.close("shutting down")
	}
	r.tasks.Wait()
	r.mu.Lock()
	conns := r.unpark(0, 0)
	r.mu.Unlock()
	r.release(conns)
}

func (r *relay) summary() string {
	r.mu.Lock()
	paths, parked := len(r.paths), len(r.parked)
	r.mu.Unlock()
	return fmt.Sprintf("paths %d (parked %d), %s", paths, parked, r.stats.String())
}

// path is one local source and its connection.
type path struct {
	relay    *relay
	id       uint64
	src      netip.AddrPort
	openedAt time.Duration
	used     atomic.Int64 // when either side last sent a datagram

	mu      sync.Mutex
	closed  bool
	conn    backend.Conn // nil until open is done
	flow    *mimic.Flow
	limit   int // longest datagram
	session *mimic.Session
	early   [][]byte // what came before conn
	control [mimic.FrameOverhead + 16]byte
	warned  bool
}

func (p *path) String() string { return fmt.Sprintf("path #%d (%v)", p.id, p.src) }

func (p *path) open() {
	r := p.relay
	defer r.tasks.Done()
	conn, err := r.backend.Open()
	if err != nil {
		r.stats.openErrors.Add(1)
		r.logf("%v: %v", p, err)
		// Keep the path for a moment, or each datagram would try again.
		select {
		case <-r.done:
		case <-time.After(openRetry):
		}
		r.remove(p, "")
		return
	}
	flow, err := mimic.NewFlow(conn.Local(), r.remote)
	if err != nil {
		r.logf("%v: %v", p, err)
		_ = conn.Release()
		r.remove(p, "")
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = conn.Release()
		return
	}
	now := r.backend.Now()
	mtu := conn.MTU()
	p.conn, p.flow, p.limit = conn, flow, flow.MaxDatagram(mtu)
	p.session = mimic.NewSession(now, uint16(min(mtu, 0xffff)-flow.IPHeaderLen()-mimic.HeaderLen), rand.Uint32)
	for _, datagram := range p.early {
		p.count(p.session.Hold(now, datagram))
	}
	p.early = nil
	p.session.Connect(now)
	p.flush()
	p.mu.Unlock()
	r.debugf("%v: leaves from %v, datagrams up to %d bytes", p, conn.Local(), p.limit)
	p.receive(conn, flow)
}

// send handles the n-byte datagram at frame[mimic.DatagramOffset:].
func (p *path) send(frame []byte, n int) {
	datagram := frame[mimic.DatagramOffset : mimic.DatagramOffset+n]
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		p.relay.stats.dropClosed.Add(1)
		return
	}
	now := p.relay.backend.Now()
	p.used.Store(int64(now))
	if p.conn == nil {
		if len(p.early) >= 64 {
			p.relay.stats.dropQueue.Add(1)
			return
		}
		p.early = append(p.early, append([]byte(nil), datagram...))
		return
	}
	if n > p.limit {
		p.oversize(n)
		return
	}
	header, verdict := p.session.Outbound(now, datagram)
	p.flush()
	if verdict == mimic.Transmit {
		p.transmit(p.flow.Encode(frame, n, header), n)
		return
	}
	p.count(verdict)
}

func (p *path) oversize(n int) {
	p.relay.stats.dropOversize.Add(1)
	if !p.warned {
		p.warned = true
		p.relay.logf("%v: dropping a datagram of %d bytes: the path takes %d (MTU %d)", p, n, p.limit, p.conn.MTU())
	}
}

func (p *path) transmit(frame []byte, n int) {
	switch err := p.conn.Send(frame); {
	case err == nil:
		p.relay.stats.sentSegments.Add(1)
		p.relay.stats.sentBytes.Add(uint64(len(frame) - mimic.Headroom + p.flow.IPHeaderLen()))
	case errors.Is(err, backend.ErrTooBig):
		p.oversize(n)
	default:
		p.relay.stats.sendErrors.Add(1)
	}
}

// flush sends the control segments the session asks for.
func (p *path) flush() {
	for _, c := range p.session.Controls() {
		p.relay.stats.controlsSent.Add(1)
		if err := p.conn.Send(p.flow.EncodeControl(p.control[:0], c)); err != nil {
			p.relay.stats.sendErrors.Add(1)
		}
	}
}

func (p *path) count(verdict mimic.Verdict) {
	s := &p.relay.stats
	switch verdict {
	case mimic.Held:
		s.held.Add(1)
	case mimic.DropQueue:
		s.dropQueue.Add(1)
	case mimic.DropWindow:
		s.dropWindow.Add(1)
	case mimic.DropBackoff:
		s.dropBackoff.Add(1)
	}
}

func (p *path) receive(conn backend.Conn, flow *mimic.Flow) {
	r := p.relay
	buf := make([]byte, backend.BufferSize)
	for {
		received, err := conn.Recv(buf)
		switch {
		case err == nil:
		case errors.Is(err, mimic.ErrTruncated):
			r.stats.truncated.Add(1)
			continue
		case errors.Is(err, mimic.ErrFragment):
			r.stats.fragments.Add(1)
			continue
		case errors.Is(err, mimic.ErrMalformed), errors.Is(err, mimic.ErrForeign):
			r.stats.malformed.Add(1)
			continue
		case errors.Is(err, backend.ErrTransient):
			r.stats.recvErrors.Add(1)
			time.Sleep(time.Millisecond)
			continue
		default:
			if !p.isClosed() {
				r.stats.recvErrors.Add(1)
				r.logf("%v: %v", p, err)
				r.remove(p, "receive error")
			}
			return
		}
		if !received.Verified && !flow.Verify(received.TCP) {
			r.stats.badChecksum.Add(1)
			continue
		}
		segment, err := mimic.Parse(received.TCP)
		if err != nil {
			r.stats.malformed.Add(1)
			continue
		}
		if received.SegmentSize == 0 && segment.Len() > p.limit {
			// Longer than any packet: several merged, boundaries unknown.
			if r.stats.merged.Add(1) == 1 {
				r.logf("%v: the system merges incoming segments; turn off receive coalescing (RSC, LRO) on the network adapter", p)
			}
			continue
		}
		for more := true; more; {
			var part mimic.Segment
			part, more = segment.Cut(received.SegmentSize)
			if more {
				r.stats.split.Add(1)
			}
			p.inbound(&part)
		}
	}
}

func (p *path) inbound(segment *mimic.Segment) {
	r := p.relay
	now := r.backend.Now()
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	age := p.session.Age(now)
	event := p.session.Inbound(now, segment)
	p.flush()
	if event == mimic.Opened {
		for _, datagram := range p.session.TakeHeld(now) {
			header, verdict := p.session.Outbound(now, datagram)
			p.flush()
			if verdict != mimic.Transmit {
				p.count(verdict)
				continue
			}
			frame := make([]byte, mimic.FrameOverhead+len(datagram))
			copy(frame[mimic.DatagramOffset:], datagram)
			p.transmit(p.flow.Encode(frame, len(datagram), header), len(datagram))
		}
	}
	p.mu.Unlock()

	switch event {
	case mimic.Deliver:
		datagram := segment.Datagram()
		p.used.Store(int64(now))
		r.stats.downPackets.Add(1)
		r.stats.downBytes.Add(uint64(len(datagram)))
		if _, err := r.local.WriteToUDPAddrPort(datagram, p.src); err != nil {
			r.stats.localErrors.Add(1)
		}
	case mimic.None:
		r.stats.controlsReceived.Add(1)
	case mimic.Opened:
		r.stats.established.Add(1)
		r.stats.handshake.max(uint64(age))
		r.debugf("%v: established in %v", p, age.Round(time.Millisecond))
	default:
		p.ended(event, age)
	}
}

func (p *path) ended(event mimic.Event, age time.Duration) {
	p.relay.stats.lost.Add(1)
	p.relay.logf("%v: %v after %v", p, event, age.Round(time.Millisecond))
}

func (p *path) tick(now time.Duration, slept bool, route netip.Addr) {
	p.mu.Lock()
	if p.closed || p.conn == nil {
		p.mu.Unlock()
		return
	}
	if route.IsValid() && !sameNetwork(route, p.conn.Local().Addr()) {
		p.mu.Unlock()
		p.relay.remove(p, fmt.Sprintf("the route now leaves from %v", route))
		return
	}
	if slept {
		p.session.Restart(now)
	}
	age := p.session.Age(now)
	event := p.session.Tick(now)
	p.flush()
	p.mu.Unlock()
	switch event {
	case mimic.None:
	case mimic.Expired:
		p.relay.remove(p, "idle")
	default:
		p.ended(event, age)
	}
}

// sameNetwork tells a change of network from IPv6 moving on to its next
// temporary address, which leaves connections on the old one alone.
func sameNetwork(a, b netip.Addr) bool {
	if a.Is6() && b.Is6() {
		return netip.PrefixFrom(a, 64).Masked().Contains(b)
	}
	return a == b
}

func (p *path) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *path) close(reason string) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.early = nil
	conn := p.conn
	if conn != nil {
		p.session.Close()
		p.flush()
		_ = conn.Close()
	}
	p.mu.Unlock()
	if conn != nil {
		p.relay.park(conn)
	}
	if reason != "" {
		p.relay.debugf("%v: closed, %s", p, reason)
	}
}
