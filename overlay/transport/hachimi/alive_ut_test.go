package hachimi

import (
	"context"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// firstRequest is far more than a new connection takes, and far less than what
// is left of the idle timeout.
const firstRequest = 3 * time.Second

// sleeper is a client behind a relay that can lose the routes of the
// connections it has, and a clock that can be set forward, as after a sleep.
type sleeper struct {
	*Client
	ahead  atomic.Int64
	routes atomic.Int64 // seen so far
	lost   atomic.Int64 // the first of them carry nothing
}

func newSleeper(t *testing.T, ctx context.Context, mode testObfsMode, server M.Socksaddr, split bool) *sleeper {
	t.Helper()
	s := new(sleeper)
	relay := startRouteRelay(t, server, func(index int) time.Duration {
		for seen := s.routes.Load(); seen <= int64(index) && !s.routes.CompareAndSwap(seen, int64(index)+1); {
			seen = s.routes.Load()
		}
		if int64(index) < s.lost.Load() {
			return -1
		}
		return 10 * time.Millisecond
	}, nil)
	options := ClientOptions{
		Context:       ctx,
		Dialer:        N.SystemDialer,
		Logger:        newTestLogger(t),
		ServerAddress: relay,
		MeowPassword:  mode.meow,
		MeowFEC:       mode.fec,
		Password:      testPassword,
		TLSConfig:     clientTLS(t, ctx),
	}
	if split {
		options.Download = &DownloadOptions{Dialer: N.SystemDialer, ServerAddress: relay}
	}
	client, err := NewClient(options)
	if err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return time.Now().Add(time.Duration(s.ahead.Load())) }
	client.clock = clock
	if split {
		client.download.clock = clock
	}
	t.Cleanup(func() { client.CloseWithError(io.EOF) })
	s.Client = client
	return s
}

func (s *sleeper) loseRoutes()               { s.lost.Store(s.routes.Load()) }
func (s *sleeper) sleep(after time.Duration) { s.ahead.Add(int64(after)) }

func (s *sleeper) current() *clientQUICConnection {
	s.connAccess.Lock()
	defer s.connAccess.Unlock()
	return s.conn
}

func (s *sleeper) open(t *testing.T, ctx context.Context) net.Conn {
	t.Helper()
	conn, err := s.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// checkEnds waits for an error that is not the deadline's.
func checkEnds(t *testing.T, conn net.Conn, within time.Duration) {
	t.Helper()
	start := time.Now()
	conn.SetReadDeadline(start.Add(within))
	_, err := conn.Read(make([]byte, 1))
	if err == nil || time.Since(start) >= within {
		t.Fatal("still open: ", err)
	}
}

func forSleepers(t *testing.T, parallel bool, run func(t *testing.T, ctx context.Context, s *sleeper)) {
	for _, mode := range append(testObfs, fecMode) {
		for _, split := range []bool{false, true} {
			name := mode.name
			if split {
				name += "/split"
			}
			t.Run(name, func(t *testing.T) {
				if parallel {
					t.Parallel()
				}
				ctx, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				run(t, ctx, newSleeper(t, ctx, mode, startService(t, ctx, mode), split))
			})
		}
	}
}

// After a sleep longer than the idle timeout the server is gone, and nobody
// says so. The next request does not wait for it, and what was open ends.
func TestSleepPastIdleTimeout(t *testing.T) {
	forSleepers(t, true, func(t *testing.T, ctx context.Context, s *sleeper) {
		before := s.open(t, ctx)
		echoOnce(t, before, 1024)
		s.loseRoutes()
		s.sleep(time.Minute)
		start := time.Now()
		echoOnce(t, s.open(t, ctx), 1024)
		if waited := time.Since(start); waited > firstRequest {
			t.Fatalf("the first request took %v", waited)
		}
		checkEnds(t, before, time.Second)
	})
}

// The same without a request: applications learn that they have to connect
// again.
func TestSleepEndsStreams(t *testing.T) {
	forSleepers(t, true, func(t *testing.T, ctx context.Context, s *sleeper) {
		before := s.open(t, ctx)
		echoOnce(t, before, 1024)
		s.loseRoutes()
		s.sleep(time.Minute)
		checkEnds(t, before, 3*silenceInterval)
	})
}

// Silent for longer than the keep-alives allow, but not for the idle timeout:
// a connection that does not answer is replaced.
func TestSilentConnectionReplaced(t *testing.T) {
	forSleepers(t, true, func(t *testing.T, ctx context.Context, s *sleeper) {
		before := s.open(t, ctx)
		echoOnce(t, before, 1024)
		old := s.current()
		s.loseRoutes()
		s.sleep(20 * time.Second)
		start := time.Now()
		echoOnce(t, s.open(t, ctx), 1024)
		if waited := time.Since(start); waited > firstRequest {
			t.Fatalf("the first request took %v", waited)
		}
		if s.current() == old {
			t.Fatal("the old connection is still in use")
		}
		checkEnds(t, before, time.Second)
	})
}

// One that answers stays, and so do its streams.
func TestSilentConnectionAnswers(t *testing.T) {
	check := func(t *testing.T, ctx context.Context, s *sleeper) {
		before := s.open(t, ctx)
		echoOnce(t, before, 1024)
		old := s.current()
		for range 3 {
			s.sleep(20 * time.Second)
			start := time.Now()
			echoOnce(t, s.open(t, ctx), 1024)
			if waited := time.Since(start); waited > firstRequest {
				t.Fatalf("the first request took %v", waited)
			}
			if s.current() != old {
				t.Fatal("the connection was replaced")
			}
			echoOnce(t, before, 1024)
		}
	}
	forSleepers(t, false, check) // alone: a late answer would have a new connection opened
	t.Run("hysteria2 server", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		check(t, ctx, newSleeper(t, ctx, testObfsMode{}, startOldService(t, ctx), false))
	})
}

// No way to the server at all: the connection is kept, for the network may
// come back before the idle timeout.
func TestSilentConnectionKept(t *testing.T) {
	forSleepers(t, true, func(t *testing.T, ctx context.Context, s *sleeper) {
		before := s.open(t, ctx)
		echoOnce(t, before, 1024)
		s.tlsConfig.SetHandshakeTimeout(300 * time.Millisecond)
		if s.download != nil {
			s.download.tlsConfig.SetHandshakeTimeout(300 * time.Millisecond)
		}
		old := s.current()
		s.lost.Store(1 << 30)
		s.sleep(20 * time.Second)
		s.open(t, ctx)
		if s.current() != old {
			t.Fatal("the connection was given up")
		}
		s.lost.Store(0)
		echoOnce(t, before, 1024)
	})
}

func TestSilenceLook(t *testing.T) {
	var s silence
	start := time.Now()
	for _, step := range []struct {
		at      time.Duration
		packets uint64
		want    time.Duration
	}{
		{0, 0, 0},
		{2, 5, 2}, // came after the look at 0
		{4, 6, 2},
		{6, 6, 4},
		{66, 7, 60}, // one came, then the machine slept: or the other way round
		{68, 7, 62},
		{70, 8, 2},
	} {
		if got := s.look(start.Add(step.at*time.Second), step.packets); got != step.want*time.Second {
			t.Fatalf("at %d s: silent for %v, want %d s", step.at, got, step.want)
		}
	}
	// a wall clock set back does not hide the time that has passed
	if got := elapsed(start, start.Add(time.Minute)); got != time.Minute {
		t.Fatal(got)
	}
}
