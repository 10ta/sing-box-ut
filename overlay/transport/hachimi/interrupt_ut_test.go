package hachimi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/route"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

func patternBytes(size int) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = fecPayloadByte(i)
	}
	return b
}

func newInterruptClient(t *testing.T, ctx context.Context, mode testObfsMode, parrot bool, server, download M.Socksaddr) *Client {
	t.Helper()
	options := ClientOptions{
		Context:       ctx,
		Dialer:        N.SystemDialer,
		Logger:        newTestLogger(t),
		ServerAddress: server,
		MeowPassword:  mode.meow,
		MeowFEC:       mode.fec,
		ChromeParrot:  parrot,
		Password:      testPassword,
		TLSConfig:     clientTLS(t, ctx),
		Congestion:    congestion.Options{Limiter: congestion.NewRateLimiter(100_000_000 / 8)},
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

// interruptingHandler sends its data and breaks off.
type interruptingHandler struct {
	echoHandler
	data []byte
}

func (h interruptingHandler) NewConnectionEx(_ context.Context, conn net.Conn, _, _ M.Socksaddr, _ N.CloseHandlerFunc) {
	go func() {
		defer conn.Close()
		if _, err := conn.Write(h.data); err != nil {
			return
		}
		conn.(interface{ InterruptWrite() }).InterruptWrite()
	}()
}

// An interrupted download arrives as far as it was written, over a path that
// loses packets, and then ends with an error; where the handshake did not
// agree on that, with EOF as before.
func TestInterruptedDownload(t *testing.T) {
	data := patternBytes(1 << 20)
	for _, test := range []struct {
		name          string
		mode          testObfsMode
		parrot, split bool
		interrupted   bool
	}{
		{name: "meow", mode: testObfs[1], interrupted: true},
		{name: "fec", mode: fecMode, interrupted: true},
		{name: "split", mode: testObfs[1], split: true, interrupted: true},
		{name: "chrome", mode: testObfs[1], parrot: true},
		{name: "plain", mode: testObfs[0]},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			start := func() M.Socksaddr {
				return startTestService(t, ctx, test.mode, interruptingHandler{data: data}, func(conn net.PacketConn) net.PacketConn {
					return newLossyConn(conn, 0.05, 10*time.Millisecond, 1)
				})
			}
			var download M.Socksaddr
			server := start()
			if test.split {
				download = start()
			}
			client := newInterruptClient(t, ctx, test.mode, test.parrot, server, download)
			for range 3 {
				conn, err := client.DialConn(ctx, M.ParseSocksaddr("file.test:80"))
				if err != nil {
					t.Fatal(err)
				}
				conn.SetReadDeadline(time.Now().Add(20 * time.Second))
				if _, err = conn.Write([]byte("request")); err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(conn)
				conn.Close()
				if !bytes.Equal(got, data) {
					t.Fatalf("got %d of %d bytes, then %v", len(got), len(data), err)
				}
				var interrupted *interruptedError
				if errors.As(err, &interrupted) != test.interrupted || !test.interrupted && err != nil {
					t.Fatalf("the download ended with %v", err)
				}
			}
		})
	}
}

// waitingHandler reads the request to its end and then asks to be told when
// the client is gone.
type waitingHandler struct {
	echoHandler
	ended, gone chan struct{}
}

func (h waitingHandler) NewConnectionEx(_ context.Context, conn net.Conn, _, _ M.Socksaddr, _ N.CloseHandlerFunc) {
	go func() {
		if _, err := io.Copy(io.Discard, conn); err != nil {
			return
		}
		N.NotifyClose(conn, func() { close(h.gone) })
		close(h.ended)
	}()
}

func TestHalfClosedStreamTellsClose(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, split := range []bool{false, true} {
		handler := waitingHandler{ended: make(chan struct{}), gone: make(chan struct{})}
		server := startTestService(t, ctx, testObfs[1], handler, nil)
		var download M.Socksaddr
		if split {
			download = startTestService(t, ctx, testObfs[1], handler, nil)
		}
		conn, err := newInterruptClient(t, ctx, testObfs[1], false, server, download).DialConn(ctx, M.ParseSocksaddr("wait.test:80"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = conn.Write([]byte("request")); err != nil {
			t.Fatal(err)
		}
		if err = N.CloseWrite(conn); err != nil {
			t.Fatal(err)
		}
		select {
		case <-handler.ended:
		case <-time.After(10 * time.Second):
			t.Fatal("the server does not see the end of the upload")
		}
		select {
		case <-handler.gone:
			t.Fatal("the client still waits for the download")
		case <-time.After(300 * time.Millisecond):
		}
		conn.Close()
		select {
		case <-handler.gone:
		case <-time.After(10 * time.Second):
			t.Fatal("the server does not notice that the client is gone")
		}
	}
}

// ---- between two routers, as in use ----

type routedHandler struct {
	echoHandler
	manager *route.ConnectionManager
}

func (h routedHandler) NewConnectionEx(ctx context.Context, conn net.Conn, _, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
	h.manager.NewConnection(ctx, N.SystemDialer, conn, adapter.InboundContext{Destination: destination}, onClose)
}

type clientDialer struct{ client *Client }

func (d clientDialer) DialContext(ctx context.Context, _ string, destination M.Socksaddr) (net.Conn, error) {
	return d.client.DialConn(ctx, destination)
}

func (d clientDialer) ListenPacket(context.Context, M.Socksaddr) (net.PacketConn, error) {
	return nil, os.ErrInvalid
}

// serveTCP hands the connections of a loopback listener to handle.
func serveTCP(t *testing.T, handle func(*net.TCPConn)) M.Socksaddr {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go handle(conn.(*net.TCPConn))
		}
	}()
	return M.SocksaddrFromNet(listener.Addr())
}

func TestRoutedStreamEnds(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	manager := route.NewConnectionManager(ctx, log.NewNOPFactory().Logger())
	mode := testObfs[1]
	server := startTestService(t, ctx, mode, routedHandler{manager: manager}, nil)
	client := newInterruptClient(t, ctx, mode, false, server, M.Socksaddr{})
	data := patternBytes(256 << 10)

	for _, test := range []struct {
		name   string
		target func(*net.TCPConn)
		app    func(*net.TCPConn) error
		reset  bool
	}{
		{
			name: "complete",
			target: func(conn *net.TCPConn) {
				defer conn.Close()
				conn.Write(data)
			},
		},
		{
			name: "reset",
			target: func(conn *net.TCPConn) {
				defer conn.Close()
				conn.Write(data)
				// A reset discards what this socket has not sent yet.
				time.Sleep(time.Second)
				conn.SetLinger(0)
			},
			reset: true,
		},
		{
			// The application ends its half and still gets the response.
			name: "half close",
			target: func(conn *net.TCPConn) {
				defer conn.Close()
				request, err := io.ReadAll(conn)
				if err != nil || string(request) != "request" {
					return
				}
				time.Sleep(200 * time.Millisecond)
				conn.Write(data)
			},
			app: func(conn *net.TCPConn) error {
				if _, err := conn.Write([]byte("request")); err != nil {
					return err
				}
				return conn.CloseWrite()
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			target := serveTCP(t, test.target)
			closed := make(chan struct{})
			entry := serveTCP(t, func(conn *net.TCPConn) {
				manager.NewConnection(ctx, clientDialer{client}, conn, adapter.InboundContext{Destination: target}, func(error) { close(closed) })
			})
			conn, err := net.Dial("tcp", entry.String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(20 * time.Second))
			if test.app != nil {
				if err = test.app(conn.(*net.TCPConn)); err != nil {
					t.Fatal(err)
				}
			}
			got, err := io.ReadAll(conn)
			if !bytes.Equal(got, data) {
				t.Fatalf("got %d of %d bytes, then %v", len(got), len(data), err)
			}
			if errors.Is(err, syscall.ECONNRESET) != test.reset || !test.reset && err != nil {
				t.Fatalf("the application's connection ended with %v", err)
			}
			conn.Close()
			select {
			case <-closed:
			case <-time.After(10 * time.Second):
				t.Fatal("the relay outlives both ends")
			}
		})
	}
}
