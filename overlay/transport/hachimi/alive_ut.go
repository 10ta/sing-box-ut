package hachimi

// Is the connection still there? QUIC gives one up when nothing has arrived
// for the idle timeout, 30 s by default, measured with a clock that stops
// while a phone or a laptop sleeps. The server's clock goes on: after a sleep
// it has closed the connection long ago, with Meow nothing tells the client so
// (a stateless reset would show what the port is), and all requests of the
// next 30 s awake went into a connection nobody listened to.
//
//   - The idle timeout also counts the time asleep. A connection over it is
//     closed as soon as the machine is awake, so that applications connect
//     again at once.
//   - A connection that has been silent for longer than its keep-alives allow
//     must answer before it gets another request. If it does not at once, a new
//     one is opened beside it, and the first of the two to answer is used.
//
// Nothing changes on the wire: the question is the authentication request
// again, which hachimi and Hysteria 2 servers answer at any time.

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/quic-go/http3"
	"github.com/sagernet/sing-box/transport/hachimi/internal/protocol"
	E "github.com/sagernet/sing/common/exceptions"
)

const (
	// How often a connection is asked whether anything has arrived. Go's timers
	// stop with the machine: they do not wake it up.
	silenceInterval = 2 * time.Second

	// How long the connection there is may take to answer before a new one is
	// opened beside it: three round trips, as mambo may have to open its own
	// connection again first, within these bounds.
	answerPatienceMin = 100 * time.Millisecond
	answerPatienceMax = time.Second
)

var errSilent = E.New("the server has fallen silent")

// silentError is errSilent in other words.
type silentError struct{ error }

func (silentError) Is(target error) bool { return target == errSilent }

// silence tells for how long nothing has arrived on a connection. quic-go
// counts packets and keeps their times to itself, so this is when the count
// was last seen to change, or rather the look before: the packet may have come
// right after that one, and the machine have slept since.
type silence struct {
	access  sync.Mutex
	packets uint64
	looked  time.Time
	heard   time.Time
}

func (s *silence) look(now time.Time, packets uint64) time.Duration {
	s.access.Lock()
	defer s.access.Unlock()
	if s.looked.IsZero() {
		s.heard = now
	} else if packets != s.packets {
		s.heard = s.looked
	}
	s.packets, s.looked = packets, now
	return elapsed(s.heard, now)
}

// elapsed includes the time asleep, which on most systems only the wall clock
// knows. The other one is there for a wall clock that is set back. One set
// forward costs a new connection.
func elapsed(from, to time.Time) time.Duration {
	return max(to.Sub(from), to.Round(0).Sub(from.Round(0)))
}

// silenceLimits are derived from the options: from suspect on, a connection
// has to answer first; at dead the server has closed it.
func silenceLimits(config *quic.Config) (suspect, dead time.Duration) {
	dead = config.MaxIdleTimeout
	suspect = dead / 2 // quic-go's limit for the period
	if config.KeepAlivePeriod > 0 {
		suspect = min(suspect, config.KeepAlivePeriod)
	}
	// The keep-alive, its answer, and one of them lost.
	return suspect * 3 / 2, dead
}

func (c *Client) now() time.Time {
	if c.clock != nil {
		return c.clock()
	}
	return time.Now()
}

// silentFor is that of the quieter one of a pair: both have to work.
func (c *clientQUICConnection) silentFor(now time.Time) time.Duration {
	silent := c.silence.look(now, c.quicConn.ConnectionStats().PacketsReceived)
	if c.download != nil {
		silent = max(silent, c.download.silentFor(now))
	}
	return silent
}

// watchSilence closes conn when it has been silent for too long, asleep or
// awake, and returns when conn has ended.
func (c *Client) watchSilence(conn *clientQUICConnection) {
	_, dead := silenceLimits(c.quicConfig)
	interval := silenceInterval
	if dead > 0 {
		interval = min(interval, max(dead/10, time.Millisecond))
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-conn.quicConn.Context().Done():
			return
		case <-ticker.C:
		}
		if silent := conn.silentFor(c.now()); dead > 0 && silent >= dead {
			c.giveUp(conn, silent)
			return
		}
	}
}

func (c *Client) giveUp(conn *clientQUICConnection, silent time.Duration) {
	err := silentError{E.New("nothing from the server for ", silent.Round(time.Second))}
	if c.logger != nil {
		c.logger.Info("closing the connection: ", err)
	}
	c.report.works(false)
	conn.closeWithError(err)
}

// usable tells whether conn can take a request now. If not, but it may still be
// there, it is returned as silent.
func (c *Client) usable(conn *clientQUICConnection) (ok bool, silent *clientQUICConnection) {
	if conn == nil || !conn.active() {
		return false, nil
	}
	suspect, dead := silenceLimits(c.quicConfig)
	silentFor := conn.silentFor(c.now())
	switch {
	case suspect <= 0 || silentFor < suspect:
		return true, nil
	case silentFor < dead:
		return false, conn
	}
	go c.giveUp(conn, silentFor)
	return false, nil
}

// open makes a new connection, or a pair.
func (c *Client) open(ctx context.Context) (*clientQUICConnection, error) {
	if c.download != nil {
		return c.offerPair(ctx)
	}
	return c.offerNew(ctx, "")
}

// renew returns old if it answers, or else a new connection in its place.
// Where neither works, old is still the better one: the network may come back.
func (c *Client) renew(ctx context.Context, old *clientQUICConnection) (*clientQUICConnection, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	answered := make(chan struct{})
	go func() {
		if old.answers(ctx) {
			close(answered)
		}
	}()
	patience := time.NewTimer(old.patience())
	defer patience.Stop()
	select {
	case <-answered:
		return old, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	case <-old.connDone:
	case <-patience.C:
	}
	type result struct {
		conn *clientQUICConnection
		err  error
	}
	opened := make(chan result, 1)
	go func() {
		conn, err := c.open(ctx)
		opened <- result{conn, err}
	}()
	select {
	case <-answered:
		go func() {
			if late := <-opened; late.conn != nil {
				late.conn.closeWithError(os.ErrClosed)
			}
		}()
		return old, nil
	case r := <-opened:
		if r.err == nil {
			old.closeWithError(errSilent)
		} else if old.active() {
			return old, nil
		}
		return r.conn, r.err
	}
}

func (c *clientQUICConnection) patience() time.Duration {
	rtt := c.quicConn.ConnectionStats().SmoothedRTT
	if c.download != nil {
		rtt = max(rtt, c.download.quicConn.ConnectionStats().SmoothedRTT)
	}
	return min(max(3*rtt, answerPatienceMin), answerPatienceMax)
}

// answers asks the server, and waits for its answer until ctx ends.
func (c *clientQUICConnection) answers(ctx context.Context) bool {
	if c.download != nil {
		download := make(chan bool, 1)
		go func() { download <- c.download.answers(ctx) }()
		return c.ask(ctx) && <-download
	}
	return c.ask(ctx)
}

func (c *clientQUICConnection) ask(ctx context.Context) bool {
	transport, ok := c.transport.(*http3.Transport)
	if !ok {
		return false
	}
	response, err := transport.RoundTripOpt(authRequest().WithContext(ctx), http3.RoundTripOpt{OnlyCachedConn: true})
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	return true
}

func authRequest() *http.Request { return serverRequest(protocol.URLPath) }

func serverRequest(path string) *http.Request {
	return &http.Request{
		Method: http.MethodPost,
		URL: &url.URL{
			Scheme: "https",
			Host:   protocol.URLHost,
			Path:   path,
		},
		Header: make(http.Header),
	}
}
