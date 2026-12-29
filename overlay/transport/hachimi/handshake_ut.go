package hachimi

// Handshakes from several source ports (handshake_ports). The
// client starts a QUIC handshake on each of a few sockets, a little apart, and
// goes on with the one that completes first. A lost packet of a handshake
// costs a timeout, which now only counts when every port loses one, and where
// the route depends on the source port the first to answer is a fast one.
//
// Nothing changes on the wire. Only the first connection authenticates, so
// the server sees one client. The others complete their handshake and close:
// a connection given up half way would have the server repeat its certificate
// until it gives up too.

import (
	"context"
	"crypto/tls"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/quic-go/http3"
	E "github.com/sagernet/sing/common/exceptions"
)

const (
	// DefaultHandshakePorts is for the outbound; ClientOptions default to 1. A
	// third port gains little more and costs the server as much as the second.
	DefaultHandshakePorts = 2
	maxHandshakePorts     = 4

	// Losses come in bursts, and a server near by answers before the next port
	// has its turn.
	handshakeStagger = 10 * time.Millisecond
)

var errHandshakeLate = E.New("another source port was faster")

// handshakeRace decides which port's connection is used.
type handshakeRace struct {
	access sync.Mutex
	winner int           // the port, from 1; 0: none yet
	won    chan struct{} // closed with winner
}

func (r *handshakeRace) claim(port int) bool {
	r.access.Lock()
	defer r.access.Unlock()
	if r.winner == 0 {
		r.winner = port
		close(r.won)
	}
	return r.winner == port
}

func (r *handshakeRace) wonBy(port int) bool {
	r.access.Lock()
	defer r.access.Unlock()
	return r.winner == port
}

// admit lets transport use the connection it dials, that is send the request
// that authenticates, only if claim says so once the handshake is complete.
func admit(transport http.RoundTripper, claim func() bool) error {
	h3, ok := transport.(*http3.Transport)
	if !ok || h3.Dial == nil {
		return E.New("handshake_ports: no control over the connection of ", fmt.Sprintf("%T", transport))
	}
	dial := h3.Dial
	h3.Dial = func(ctx context.Context, address string, tlsConfig *tls.Config, config *quic.Config) (*quic.Conn, error) {
		conn, err := dial(ctx, address, tlsConfig, config)
		if err != nil {
			return nil, err
		}
		select {
		case <-conn.HandshakeComplete():
			if !claim() {
				err = errHandshakeLate
			}
		case <-conn.Context().Done():
			err = context.Cause(conn.Context())
		case <-ctx.Done():
			err = context.Cause(ctx)
		}
		if err != nil {
			_ = conn.CloseWithError(0, "")
			return nil, err
		}
		return conn, nil
	}
	return nil
}

// offerRace is offerNew from up to HandshakePorts source ports.
func (c *Client) offerRace(ctx context.Context, split string) (*clientQUICConnection, error) {
	type result struct {
		port    int
		attempt *attempt
		conn    *clientQUICConnection
		err     error
	}
	var (
		ports   = c.handshakePorts
		race    = &handshakeRace{won: make(chan struct{})}
		results = make(chan result, ports)
		first   = c.newAttempt(split)
		running sync.WaitGroup
	)
	// ctx ends with the offer. What is left of the race then has the time of a
	// handshake to finish, as long as the client is there.
	raceCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() { cancel(context.Cause(ctx)) })
	stopClient := func() bool { return true }
	if c.ctx != nil {
		stopClient = context.AfterFunc(c.ctx, func() { cancel(context.Cause(c.ctx)) })
	}
	defer func() {
		stop()
		go func() {
			running.Wait()
			stopClient()
			cancel(nil)
		}()
	}()

	started, pending := 0, 0
	start := func() {
		started++
		pending++
		port, attempt := started, first.on(started, ports)
		running.Add(1)
		go func() {
			defer running.Done()
			conn, err := c.offerOn(raceCtx, attempt, split, func() bool { return race.claim(port) })
			results <- result{port, attempt, conn, err}
		}()
	}
	start()
	timer := time.NewTimer(handshakeStagger)
	defer timer.Stop()
	next, won := timer.C, race.won
	var failed *result
	for pending > 0 {
		select {
		case <-next:
			start()
			if started == ports {
				next = nil
			} else {
				timer.Reset(handshakeStagger)
			}
		case <-won:
			next, won = nil, nil
		case r := <-results:
			pending--
			if r.err == nil {
				return r.conn, nil
			}
			if failed == nil || race.wonBy(r.port) {
				failed = &r
			}
			if race.wonBy(r.port) {
				pending = 0 // refused: the others would be too
			}
		}
	}
	failed.attempt.logFailure()
	return nil, failed.err
}
