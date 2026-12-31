package reroute

import (
	"context"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
)

// echoConn answers each DNS query after delay, except every dropEvery-th
// (counted from 1; 0 drops none).
type echoConn struct {
	net.Conn
	delay     time.Duration
	dropEvery int

	access  sync.Mutex
	writes  int
	closed  bool
	answers chan []byte
	done    chan struct{}
}

func newEchoConn(delay time.Duration, dropEvery int) *echoConn {
	return &echoConn{delay: delay, dropEvery: dropEvery, answers: make(chan []byte, 256), done: make(chan struct{})}
}

func (c *echoConn) Write(p []byte) (int, error) {
	c.access.Lock()
	c.writes++
	drop := c.dropEvery > 0 && c.writes%c.dropEvery == 0
	c.access.Unlock()
	if !drop {
		answer := append([]byte(nil), p...)
		answer[2] |= 0x80
		time.AfterFunc(c.delay, func() {
			select {
			case c.answers <- answer:
			case <-c.done:
			}
		})
	}
	return len(p), nil
}

func (c *echoConn) Read(p []byte) (int, error) {
	select {
	case answer := <-c.answers:
		return copy(p, answer), nil
	case <-c.done:
		return 0, os.ErrClosed
	}
}

func (c *echoConn) Close() error {
	c.access.Lock()
	defer c.access.Unlock()
	if !c.closed {
		c.closed = true
		close(c.done)
	}
	return nil
}

type echoDialer struct {
	conn *echoConn
	err  error
}

func (d echoDialer) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	if d.err != nil {
		return nil, d.err
	}
	return d.conn, nil
}

func (d echoDialer) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	return nil, E.New("not used")
}

func TestProbeCountsLoss(t *testing.T) {
	target, _ := ParseProbe("")
	result, ok := NewProbe(target, 40)(context.Background(), echoDialer{conn: newEchoConn(10*time.Millisecond, 10)})
	if !ok {
		t.Fatal("not measured")
	}
	if result.Samples != 40 || result.Failures != 4 {
		t.Fatalf("samples %d, failures %d; want 40, 4", result.Samples, result.Failures)
	}
	if result.Median < 10 || result.Median > 200 {
		t.Fatalf("median %d ms for answers after 10 ms", result.Median)
	}
	// 10 % loss is 100 ms of score on top of p90.
	if score := result.Score(DefaultLossPenalty); score != uint32(result.P90)+100 {
		t.Fatalf("score %d, p90 %d", score, result.P90)
	}
}

func TestProbeEndsWhenEveryAnswerIsIn(t *testing.T) {
	target, _ := ParseProbe("")
	start := time.Now()
	result, ok := NewProbe(target, 20)(context.Background(), echoDialer{conn: newEchoConn(time.Millisecond, 0)})
	if !ok || result.Failures != 0 || result.Samples != 20 {
		t.Fatalf("result %+v ok %v", result, ok)
	}
	if elapsed := time.Since(start); elapsed > 19*probeSpacing+probeLinger/2 {
		t.Fatalf("waited %v after every answer was in", elapsed)
	}
}

func TestProbeWithoutUDPLosesEverything(t *testing.T) {
	target, _ := ParseProbe("")
	result, ok := NewProbe(target, 20)(context.Background(), echoDialer{err: E.New("udp disabled")})
	if !ok || result.Usable() || result.Samples != 20 {
		t.Fatalf("result %+v ok %v", result, ok)
	}
}

func TestProbeStopsWithContext(t *testing.T) {
	target, _ := ParseProbe("")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, ok := NewProbe(target, 200)(ctx, echoDialer{conn: newEchoConn(time.Millisecond, 0)}); ok {
		t.Fatal("measured after the context ended")
	}
}

func TestParseProbe(t *testing.T) {
	if address, err := ParseProbe(""); err != nil || address.String() != DefaultProbe {
		t.Fatalf("default %v %v", address, err)
	}
	for _, bad := range []string{"dns.google:53", "8.8.8.8", "8.8.8.8:0"} {
		if _, err := ParseProbe(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestProbeQuery(t *testing.T) {
	query := probeQuery(0x1234)
	want := "\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x03one\x03one\x03one\x03one\x00\x00\x01\x00\x01"
	if string(query) != want {
		t.Fatalf("query %q", query)
	}
}
