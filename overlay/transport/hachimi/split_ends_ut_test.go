package hachimi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// The two connections of a pair may have settings of their own, and then agree
// on different things with the server. What the server sends for a request goes
// by the connection that carries it: the download.

// endingHandler ends each download as its destination says.
type endingHandler struct {
	echoHandler
	data []byte
}

func (h endingHandler) NewConnectionEx(_ context.Context, conn net.Conn, _, destination M.Socksaddr, _ N.CloseHandlerFunc) {
	go func() {
		defer conn.Close()
		switch destination.Fqdn {
		case "refused.test":
			conn.(N.HandshakeFailure).HandshakeFailure(errors.New("nobody there"))
			return
		case "half.test": // answers once the client has ended its side
			if request, err := io.ReadAll(conn); err != nil || string(request) != "request" {
				return
			}
		}
		if _, err := conn.Write(h.data); err != nil {
			return
		}
		if destination.Fqdn == "broken.test" {
			conn.(interface{ InterruptWrite() }).InterruptWrite()
		}
	}()
}

func TestSplitEnds(t *testing.T) {
	plain, data := testObfs[0], patternBytes(512<<10)
	for _, test := range []struct {
		name        string
		up, down    testObfsMode
		parrot      bool
		interrupted bool // told apart from a complete download
	}{
		{name: "fec both", up: fecMode, down: fecMode, interrupted: true},
		{name: "plain up, fec down", up: plain, down: fecMode, interrupted: true},
		{name: "fec up, plain down", up: fecMode, down: plain},
		{name: "chrome", up: fecMode, down: fecMode, parrot: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			start := func(mode testObfsMode) M.Socksaddr {
				return startTestService(t, ctx, mode, endingHandler{data: data}, func(conn net.PacketConn) net.PacketConn {
					return newLossyConn(conn, 0.05, 10*time.Millisecond, 1)
				})
			}
			client, err := NewClient(ClientOptions{
				Context: ctx, Dialer: N.SystemDialer, Logger: newTestLogger(t), ServerAddress: start(test.up),
				Password: testPassword, MeowPassword: test.up.meow, MeowFEC: test.up.fec, TLSConfig: clientTLS(t, ctx),
				PathSelection: PathSelectionOptions{Enabled: true}, ChromeParrot: test.parrot,
				Congestion: congestion.Options{Limiter: congestion.NewRateLimiter(100_000_000 / 8)},
				Download: &DownloadOptions{Dialer: N.SystemDialer, ServerAddress: start(test.down), Configure: func(o *ClientOptions) {
					o.MeowPassword, o.MeowFEC = test.down.meow, test.down.fec
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseWithError(io.EOF)

			for range 3 {
				for _, destination := range []string{"broken.test", "complete.test", "half.test", "refused.test"} {
					conn, err := client.DialConn(ctx, M.ParseSocksaddr(destination+":80"))
					if err != nil {
						t.Fatal(err)
					}
					conn.SetReadDeadline(time.Now().Add(20 * time.Second))
					if _, err = conn.Write([]byte("request")); err != nil {
						t.Fatal(err)
					}
					if destination == "half.test" {
						if err = N.CloseWrite(conn); err != nil {
							t.Fatal(err)
						}
					}
					got, err := io.ReadAll(conn)
					conn.Close()
					if destination == "refused.test" {
						if err == nil || !strings.Contains(err.Error(), "nobody there") {
							t.Errorf("%s: ended with %v", destination, err)
						}
						continue
					}
					if !bytes.Equal(got, data) {
						t.Errorf("%s: got %d of %d bytes, then %v", destination, len(got), len(data), err)
					}
					var interrupted *interruptedError
					want := destination == "broken.test" && test.interrupted
					if errors.As(err, &interrupted) != want || !want && err != nil {
						t.Errorf("%s: ended with %v", destination, err)
					}
				}
			}

			// The cases are only what they say if the handshakes agreed on it.
			up, down := currentPair(t, client)
			for _, leg := range []struct {
				name string
				conn *clientQUICConnection
				mode testObfsMode
			}{{splitUpload, up, test.up}, {splitDownload, down, test.down}} {
				agreed := leg.conn.quicConn.ConnectionState().SupportsStreamResetPartialDelivery
				if want := leg.mode.meow != "" && !test.parrot; (agreed.Local && agreed.Remote) != want {
					t.Errorf("%s: a reset that delivers what was written: %+v, want %v", leg.name, agreed, want)
				}
			}
		})
	}
}

// startupHandler tells whether the response goes ahead of established streams.
type startupHandler struct {
	echoHandler
	ahead chan bool
}

func (h startupHandler) NewConnectionEx(_ context.Context, conn net.Conn, _, _ M.Socksaddr, _ N.CloseHandlerFunc) {
	startup := &conn.(*splitServerConn).startup
	h.ahead <- startup.remaining == startupBytes && !startup.over
	conn.Close()
}

func TestSplitStreamStartup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, down := range []bool{false, true} {
		handler := startupHandler{ahead: make(chan bool, 1)}
		start := func(startup bool) M.Socksaddr {
			return startMeterService(t, ctx, fecMode, handler, nil, "127.0.0.1:0", 100, startup)
		}
		client := newSplitClient(t, ctx, fecMode, start(!down), start(down))
		conn, err := client.DialConn(ctx, M.ParseSocksaddr("any.test:80"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = conn.Write([]byte("request")); err != nil {
			t.Fatal(err)
		}
		select {
		case ahead := <-handler.ahead:
			if ahead != down {
				t.Errorf("stream_startup of the upload's inbound is %v, of the download's %v: the response goes ahead: %v", !down, down, ahead)
			}
		case <-ctx.Done():
			t.Fatal("no request")
		}
		conn.Close()
	}
}
