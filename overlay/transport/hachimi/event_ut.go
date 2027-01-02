package hachimi

// The events of a connection, with hachimi_trace:
//
//	event: open c=… role=… local=… peer=… outer=0.16s quic=0.32s auth=0.15s port=1/3
//	event: fail c=… role=… peer=… stage=quic after=15.0s rx=0 reason="…"
//	event: close c=… role=… by=timeout life=93.1s sent=… received=… reason="…"
//
// The stages of a client: dial (no socket), outer (mambo's TCP handshake,
// where this process sees it), quic, auth. outer is part of quic.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/quic-go"
	quicCongestion "github.com/sagernet/quic-go/congestion"
	"github.com/sagernet/sing/common"
	M "github.com/sagernet/sing/common/metadata"
)

// outerConn is a socket with a handshake of its own, such as mambo.Conn.
type outerConn interface {
	Established() (after time.Duration, ok bool)
}

func seconds(d time.Duration) string { return fmt.Sprintf("%.2fs", d.Seconds()) }

// attempt times one connection of a client; nil without hachimi_trace.
type attempt struct {
	client *Client
	label  string
	start  time.Time
	outer  outerConn
	fec    *fecClientConn
	shaken atomic.Int64 // when the QUIC handshake was done, from start

	// One of several ports (handshake_ut.go): the race says which failure
	// counts.
	port, ports int
	failure     string
	failedAs    evidenceRecord // evidence_ut.go
}

func (c *Client) newAttempt(split string) *attempt {
	if !c.trace || c.logger == nil {
		return nil
	}
	return &attempt{client: c, label: traceLabel(split), start: time.Now()}
}

// on is the attempt of one of several ports, timed from the first.
func (a *attempt) on(port, ports int) *attempt {
	if a == nil {
		return nil
	}
	return &attempt{client: a.client, label: a.label, start: a.start, port: port, ports: ports}
}

func (a *attempt) logFailure() {
	if a != nil && a.failure != "" {
		a.client.logger.Info(a.failure)
		if sink := a.client.evidence; sink != nil {
			sink.evidence(a.failedAs)
		}
	}
}

func (a *attempt) dialed(conn net.Conn) {
	if a != nil {
		a.outer, _ = common.Cast[outerConn](conn)
	}
}

// watch notes in ctx when the request leaves: http3 holds it back until the
// handshake is complete.
func (a *attempt) watch(ctx context.Context) context.Context {
	if a == nil {
		return ctx
	}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteHeaders: func() { a.shaken.CompareAndSwap(0, int64(time.Since(a.start))) },
	})
}

func (a *attempt) opened(quicConn *quic.Conn) {
	if a == nil {
		return
	}
	line := fmt.Sprint("event: open ", a.label, " local=", quicConn.LocalAddr(), " peer=", quicConn.RemoteAddr())
	n := make(map[string]int64)
	if a.outer != nil {
		if after, ok := a.outer.Established(); ok {
			line += " outer=" + seconds(after)
			n["outer_us"] = after.Microseconds()
		}
	}
	shaken := time.Duration(a.shaken.Load())
	authenticated := time.Since(a.start) - shaken
	line += " quic=" + seconds(shaken) + " auth=" + seconds(authenticated)
	n["quic_us"], n["auth_us"] = shaken.Microseconds(), authenticated.Microseconds()
	if a.ports > 1 {
		line += fmt.Sprintf(" port=%d/%d", a.port, a.ports)
		n["port"], n["ports"] = int64(a.port), int64(a.ports)
	}
	a.client.logger.Info(line)
	if e := newConnEvidence(a.client.evidence, a.label); e != nil {
		e.record("open", n, nil)
	}
}

func (a *attempt) failed(stage string, err error) {
	if a == nil {
		return
	}
	if stage == "" {
		stage = "quic"
		if a.shaken.Load() != 0 {
			stage = "auth"
		} else if a.outer != nil {
			if _, ok := a.outer.Established(); !ok {
				stage = "outer"
			}
		}
	}
	line := fmt.Sprint("event: fail ", a.label, " peer=", a.client.serverAddr, " stage=", stage, " after=", seconds(time.Since(a.start)))
	n := map[string]int64{"after_us": time.Since(a.start).Microseconds()}
	if a.fec != nil {
		rx := a.fec.stats.rx.sample()
		line += fmt.Sprint(" rx=", rx.source+rx.repair+rx.plain+rx.tally)
		n["rx_bytes"] = int64(rx.source + rx.repair + rx.plain + rx.tally)
	}
	line += fmt.Sprintf(" reason=%q", err.Error())
	if a.ports > 1 {
		n["port"], n["ports"] = int64(a.port), int64(a.ports)
	}
	label := labelOf(a.label)
	a.failure, a.failedAs = line, evidenceRecord{Kind: "fail", Conn: label.c, Leg: label.leg, N: n, S: map[string]string{"stage": stage, "reason": evidenceReason(err)}}
	if a.ports > 1 {
		return
	}
	a.logFailure()
}

// closedBy says which side ended a connection, from its context's cause.
func closedBy(err error) string {
	var (
		application *quic.ApplicationError
		transport   *quic.TransportError
		reset       *quic.StatelessResetError
		idle        *quic.IdleTimeoutError
	)
	switch {
	case errors.As(err, &application):
		if !application.Remote {
			return "local"
		}
		return "peer"
	case errors.As(err, &transport):
		if !transport.Remote {
			return "local"
		}
		return "peer"
	case errors.As(err, &reset):
		return "peer"
	case errors.As(err, &idle):
		return "timeout"
	default:
		return "network"
	}
}

// closeNote is why this end closes a connection.
type closeNote struct {
	err  error
	open bool // the connection had not ended yet
}

// closing notes why this end closes the connection; the first reason counts.
func (w *connWatch) closing(err error) {
	if w != nil && err != nil {
		w.reason.CompareAndSwap(nil, &closeNote{err, w.quicConn.Context().Err() == nil})
	}
}

// by is closedBy, except where this end decided first and the peer's close
// overtook its own: with a split pair, closing one connection makes the peer
// close the other at once.
func (n *closeNote) by(cause error) string {
	by := closedBy(cause)
	if by == "peer" && n != nil && n.open && closedBy(n.err) == "network" {
		return "local" // for a reason of its own, not an error of the connection
	}
	return by
}

func (w *connWatch) closed(now time.Time) {
	cause := context.Cause(w.quicConn.Context())
	reason, noted := cause, w.reason.Load()
	if noted != nil {
		reason = noted.err
	}
	stats := w.quicConn.ConnectionStats()
	w.logger.Info("event: close ", w.label, " by=", noted.by(cause), fmt.Sprintf(" life=%.1fs", now.Sub(w.start).Seconds()),
		" sent=", stats.BytesSent, " received=", stats.BytesReceived, fmt.Sprintf(" reason=%q", fmt.Sprint(reason)))
	w.evidenceClose(noted.by(cause), reason, now.Sub(w.start))
}

// ---- server ----

// openWatch is called once the connection has authenticated.
func (s *serverSession[U]) openWatch(split string, sender quicCongestion.CongestionControlEx) {
	if !s.trace || s.logger == nil {
		return
	}
	label := traceLabel(split)
	s.logger.Info("event: open ", label, " peer=", s.quicConn.RemoteAddr(), " auth=", seconds(time.Since(s.accepted)))
	s.watch = newConnWatch(s.logger, s.quicConn, sender, true, label, nil, func() *FECStats {
		if s.fecConn == nil {
			return nil
		}
		// Per address: a migration changes it.
		stats, _ := s.fecConn.PeerStats(s.quicConn.RemoteAddr())
		return stats
	}, newConnEvidence(s.evidence.sink(), label))
	if e := s.watch.evidence; e != nil {
		e.record("open", map[string]int64{"auth_us": time.Since(s.accepted).Microseconds()}, nil)
		if s.split.complete() {
			e.record("pair", nil, nil)
		}
	}
}

// pairSlowAfter is how late the second stream of a TCP connection may be. The
// connection starts, and is logged, only with both.
const pairSlowAfter = time.Second

func (w *connWatch) paired(waited time.Duration, format string, args ...any) {
	if w != nil && waited >= pairSlowAfter {
		w.logger.Info("stall: pair: ", fmt.Sprintf(format, args...), " ", seconds(waited), " later; ", w.label)
	}
}

// targetWait is the server's half of the stall log: how long the target of a
// TCP connection leaves what the client sent without an answer. With the
// client's line for the same stream it tells a slow target from a slow
// tunnel. nil without hachimi_trace.
type targetWait struct {
	watch       *connWatch
	destination M.Socksaddr

	access sync.Mutex
	start  time.Time
	dialed time.Duration // from start; zero until the target is connected
	since  time.Time     // the last data for the target; zero: answered
}

func (w *connWatch) target(destination M.Socksaddr) *targetWait {
	if w == nil {
		return nil
	}
	return &targetWait{watch: w, destination: destination, start: time.Now()}
}

func (t *targetWait) connected() {
	if t == nil {
		return
	}
	t.access.Lock()
	t.dialed = max(time.Since(t.start), 1)
	t.access.Unlock()
}

func (t *targetWait) asked() {
	if t == nil {
		return
	}
	now := time.Now()
	t.access.Lock()
	t.since = now
	t.access.Unlock()
}

func (t *targetWait) answered() { t.end("answered %s after the last data for it") }
func (t *targetWait) closed()   { t.end("closed %s after the last data for it, no answer") }

func (t *targetWait) end(format string) {
	if t == nil {
		return
	}
	t.access.Lock()
	since, dialed := t.since, t.dialed
	t.since = time.Time{}
	t.access.Unlock()
	if since.IsZero() {
		return
	}
	now := time.Now()
	if now.Sub(since) < streamSlowAfter {
		return
	}
	// One line a second: a client can leave many targets at once.
	w := t.watch
	last := w.targetLogged.Load()
	if last != 0 && now.UnixNano()-last < int64(time.Second) || !w.targetLogged.CompareAndSwap(last, now.UnixNano()) {
		w.targetSkipped.Add(1)
		return
	}
	line := fmt.Sprintf(format, seconds(now.Sub(since)))
	if dialed == 0 {
		line += "; not connected"
	} else {
		line += "; connected in " + seconds(dialed)
	}
	if skipped := w.targetSkipped.Swap(0); skipped > 0 {
		line += fmt.Sprintf("; %d more not logged", skipped)
	}
	w.logger.Info("stall: target ", t.destination, ": ", line, "; ", w.label)
}
