package hachimi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

func (l *testLogger) count(part string) (n int) {
	l.access.Lock()
	defer l.access.Unlock()
	for _, line := range l.lines {
		if strings.Contains(line, part) {
			n++
		}
	}
	return n
}

func newRaceClient(t *testing.T, ctx context.Context, mode testObfsMode, logger *testLogger, server, download M.Socksaddr) *Client {
	t.Helper()
	options := ClientOptions{
		Context:        ctx,
		Dialer:         N.SystemDialer,
		Logger:         logger,
		Trace:          true,
		ServerAddress:  server,
		MeowPassword:   mode.meow,
		MeowFEC:        mode.fec,
		Password:       testPassword,
		TLSConfig:      clientTLS(t, ctx),
		PathSelection:  PathSelectionOptions{Enabled: mode.fec}, // the race does not depend on it
		HandshakePorts: 3,
	}
	if download.IsValid() {
		options.Download = &DownloadOptions{Dialer: N.SystemDialer, ServerAddress: download}
	}
	client, err := NewClient(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.CloseWithError(io.EOF) })
	return client
}

// The first port gets a slow route or none at all: the connection does not
// wait for it, and the server authenticates one client only.
func TestHandshakePorts(t *testing.T) {
	for _, mode := range append(testObfs, fecMode) {
		for _, first := range []time.Duration{time.Second, -1} {
			t.Run(mode.name+"/"+first.String(), func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				serverLog, clientLog := newTestLogger(t), newTestLogger(t)
				server := startLoggedService(t, ctx, mode, echoHandler{}, nil, "127.0.0.1:0", 100, false, serverLog, true)
				relay := startRouteRelay(t, server, func(index int) time.Duration {
					if index == 0 {
						return first
					}
					return 20 * time.Millisecond
				}, nil)
				client := newRaceClient(t, ctx, mode, clientLog, relay, M.Socksaddr{})
				start := time.Now()
				conn, err := client.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				if elapsed := time.Since(start); elapsed > time.Second {
					t.Fatalf("connected after %v", elapsed)
				}
				echoOnce(t, conn, 1024)
				time.Sleep(300 * time.Millisecond) // the other fast port completes and closes
				echoOnce(t, conn, 1024)
				if n := serverLog.count("event: open"); n != 1 {
					t.Fatalf("%d connections authenticated", n)
				}
				if clientLog.count("event: open") != 1 || clientLog.count("event: fail") != 0 {
					t.Fatal("the client logs more than the connection it uses")
				}
			})
		}
	}
}

// With port hopping, every hopping socket takes part.
func TestHandshakePortsHopping(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mode := testObfs[len(testObfs)-1]
	serverLog, clientLog := newTestLogger(t), newTestLogger(t)
	server := startLoggedService(t, ctx, mode, echoHandler{}, nil, "127.0.0.1:0", 100, false, serverLog, true)
	relay := startRouteRelay(t, server, func(index int) time.Duration {
		if index == 0 {
			return -1
		}
		return 10 * time.Millisecond
	}, nil)
	client, err := NewClient(ClientOptions{
		Context:        ctx,
		Dialer:         N.SystemDialer,
		Logger:         clientLog,
		Trace:          true,
		ServerAddress:  relay,
		ServerPorts:    []string{fmt.Sprintf("%d:%d", relay.Port, relay.Port)},
		MeowPassword:   mode.meow,
		Password:       testPassword,
		TLSConfig:      clientTLS(t, ctx),
		HandshakePorts: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.CloseWithError(io.EOF) })
	start := time.Now()
	conn, err := client.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("connected after %v", elapsed)
	}
	echoOnce(t, conn, 1024)
	if n := serverLog.count("event: open"); n != 1 {
		t.Fatalf("%d connections authenticated", n)
	}
}

func TestHandshakePortsRange(t *testing.T) {
	for _, ports := range []int{-1, maxHandshakePorts + 1} {
		_, err := NewClient(ClientOptions{TLSConfig: clientTLS(t, context.Background()), HandshakePorts: ports})
		if err == nil {
			t.Errorf("%d accepted", ports)
		}
	}
}

// Each of a pair of connections has its own race.
func TestHandshakePortsSplit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logger := newTestLogger(t)
	server := startService(t, ctx, fecMode)
	relay := func() M.Socksaddr {
		return startRouteRelay(t, server, func(index int) time.Duration {
			if index == 0 {
				return -1
			}
			return 10 * time.Millisecond
		}, nil)
	}
	client := newRaceClient(t, ctx, fecMode, logger, relay(), relay())
	conn, err := client.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	echoOnce(t, conn, 1024)
	if n := logger.count("event: open"); n != 2 {
		t.Fatalf("%d connections, want 2", n)
	}
}

func silentServer(t *testing.T) M.Socksaddr {
	t.Helper()
	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { silent.Close() })
	return M.SocksaddrFromNet(silent.LocalAddr())
}

func TestHandshakePortsFail(t *testing.T) {
	t.Run("no answer", func(t *testing.T) {
		logger := newTestLogger(t)
		client := newRaceClient(t, context.Background(), fecMode, logger, silentServer(t), M.Socksaddr{})
		client.tlsConfig.SetHandshakeTimeout(500 * time.Millisecond)
		if _, err := client.DialConn(context.Background(), M.ParseSocksaddr("echo.test:80")); err == nil {
			t.Fatal("connected to nobody")
		}
		if n := logger.count("event: fail"); n != 1 {
			t.Fatalf("%d failures logged, want 1", n)
		}
	})
	t.Run("refused", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		logger := newTestLogger(t)
		client := newRaceClient(t, ctx, fecMode, logger, startService(t, ctx, fecMode), M.Socksaddr{})
		client.password = "wrong"
		_, err := client.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
		if err == nil || !strings.Contains(err.Error(), "authentication failed") {
			t.Fatal(err)
		}
		if logger.count("event: fail") != 1 || !logger.has("event: fail", "stage=auth") {
			t.Fatal("the refusal is not logged once")
		}
	})
	t.Run("closed", func(t *testing.T) {
		client := newRaceClient(t, context.Background(), fecMode, newTestLogger(t), silentServer(t), M.Socksaddr{})
		closed := errors.New("closed by the test")
		time.AfterFunc(200*time.Millisecond, func() { client.CloseWithError(closed) })
		start := time.Now()
		_, err := client.DialConn(context.Background(), M.ParseSocksaddr("echo.test:80"))
		if !errors.Is(err, closed) || time.Since(start) > 5*time.Second {
			t.Fatalf("%v after %v", err, time.Since(start))
		}
	})
}
