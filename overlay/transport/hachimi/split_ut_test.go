package hachimi

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

func newSplitClient(t *testing.T, ctx context.Context, mode testObfsMode, upload, download M.Socksaddr) *Client {
	t.Helper()
	client, err := NewClient(ClientOptions{
		Context:       ctx,
		Dialer:        N.SystemDialer,
		Logger:        newTestLogger(t),
		ServerAddress: upload,
		MeowPassword:  mode.meow,
		MeowFEC:       mode.fec,
		ChromeParrot:  mode.meow != "",
		Password:      testPassword,
		TLSConfig:     clientTLS(t, ctx),
		Congestion:    congestion.Options{Limiter: congestion.NewRateLimiter(100_000_000 / 8)},
		Download:      &DownloadOptions{Dialer: N.SystemDialer, ServerAddress: download},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.CloseWithError(io.EOF) })
	return client
}

func currentPair(t *testing.T, client *Client) (upload, download *clientQUICConnection) {
	t.Helper()
	client.connAccess.Lock()
	defer client.connAccess.Unlock()
	if client.conn == nil || client.conn.download == nil {
		t.Fatal("no pair of connections")
	}
	return client.conn, client.conn.download
}

// The two connections reach two services, as with a port for mambo and one
// for UDP. The counters are those of the server's sockets.
func TestSplit(t *testing.T) {
	for _, mode := range append(testObfs, fecMode) {
		t.Run(mode.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			upMeter, downMeter := new(wireMeter), new(wireMeter)
			upload := startTestService(t, ctx, mode, echoHandler{}, func(pc net.PacketConn) net.PacketConn { upMeter.PacketConn = pc; return upMeter })
			download := startTestService(t, ctx, mode, echoHandler{}, func(pc net.PacketConn) net.PacketConn { downMeter.PacketConn = pc; return downMeter })
			client := newSplitClient(t, ctx, mode, upload, download)
			checkEcho(t, ctx, client) // 4 MiB each way

			const size, few = 4 << 20, 4 << 20 / 10
			if n := upMeter.up.Load(); n < size {
				t.Errorf("upload connection: only %d bytes up", n)
			}
			if n := upMeter.down.Load(); n > few {
				t.Errorf("upload connection: %d bytes down", n)
			}
			if n := downMeter.down.Load(); n < size {
				t.Errorf("download connection: only %d bytes down", n)
			}
			if n := downMeter.up.Load(); n > few {
				t.Errorf("download connection: %d bytes up", n)
			}

			// Many streams at once, each with its own content.
			var streams sync.WaitGroup
			for range 32 {
				streams.Add(1)
				go func() {
					defer streams.Done()
					if err := smallEcho(ctx, client); err != nil {
						t.Error(err)
					}
				}()
			}
			streams.Wait()

			// Either one takes the other with it; the next stream opens a new pair.
			for _, end := range []string{splitUpload, splitDownload} {
				up, down := currentPair(t, client)
				first, second := up, down
				if end == splitDownload {
					first, second = down, up
				}
				first.quicConn.CloseWithError(0, "")
				select {
				case <-second.connDone:
				case <-time.After(5 * time.Second):
					t.Fatalf("the other connection outlives the %s connection", end)
				}
				if err := smallEcho(ctx, client); err != nil {
					t.Fatalf("after the end of the %s connection: %v", end, err)
				}
				if again, _ := currentPair(t, client); again == up {
					t.Fatal("still the old pair")
				}
			}
		})
	}
}

func smallEcho(ctx context.Context, client *Client) error {
	conn, err := client.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	payload := make([]byte, 20_000)
	_, _ = rand.Read(payload)
	if _, err = conn.Write(payload); err != nil {
		return err
	}
	echoed := make([]byte, len(payload))
	if _, err = io.ReadFull(conn, echoed); err != nil {
		return err
	}
	if !bytes.Equal(payload, echoed) {
		return E.New("the echo differs")
	}
	return nil
}

type refusingHandler struct{ echoHandler }

func (refusingHandler) NewConnectionEx(_ context.Context, conn net.Conn, _, _ M.Socksaddr, _ N.CloseHandlerFunc) {
	go func() {
		conn.(N.HandshakeFailure).HandshakeFailure(errors.New("nobody there"))
		conn.Close()
	}()
}

func TestSplitRefused(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	upload := startTestService(t, ctx, fecMode, refusingHandler{}, nil)
	download := startTestService(t, ctx, fecMode, refusingHandler{}, nil)
	client := newSplitClient(t, ctx, fecMode, upload, download)
	conn, err := client.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err = conn.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	_, err = conn.Read(make([]byte, 1))
	if err == nil || !strings.Contains(err.Error(), "nobody there") {
		t.Fatal("read: ", err)
	}

	// A deadline ends a read on the download connection.
	quiet := startTestService(t, ctx, fecMode, echoHandler{}, nil)
	client = newSplitClient(t, ctx, fecMode, quiet, quiet)
	conn, err = client.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(50 * time.Millisecond))
	var timeout net.Error
	if _, err = conn.Read(make([]byte, 1)); !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatal("read past the deadline: ", err)
	}
}

// Without the other half there is no connection, and nothing of it remains.
func TestSplitHalfUnreachable(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := startTestService(t, ctx, fecMode, echoHandler{}, nil)
	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	client := newSplitClient(t, ctx, fecMode, server, M.SocksaddrFromNet(silent.LocalAddr()))
	client.download.tlsConfig.SetHandshakeTimeout(time.Second)
	_, err = client.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
	if err == nil || !strings.Contains(err.Error(), splitDownload) {
		t.Fatal("dial: ", err)
	}
}

func TestServerSplitPairs(t *testing.T) {
	id := strings.Repeat("0123456789abcdef", 2)
	var closed []string
	half := func(name string) *splitHalf {
		return &splitHalf{close: func(error) { closed = append(closed, name) }}
	}
	for _, header := range []string{"", "upload", "upload ", "sideways " + id, "upload " + id[1:], id} {
		if split, _ := joinServerSplit("a", header, half("bad")); split != nil {
			t.Fatalf("accepted %q", header)
		}
	}
	split, direction := joinServerSplit("a", "upload "+id, half("up"))
	if split == nil || direction != splitUpload || split.replyConn(direction) != nil {
		t.Fatal("first half")
	}
	if again, _ := joinServerSplit("a", "upload "+id, half("twice")); again != nil {
		t.Fatal("the same direction twice")
	}
	other, _ := joinServerSplit("b", "download "+id, half("other user"))
	if other == nil || other == split {
		t.Fatal("joined the pair of another user")
	}
	if pair, _ := joinServerSplit("a", "download "+id, half("down")); pair != split {
		t.Fatal("second half")
	}
	select {
	case <-split.ready:
	default:
		t.Fatal("not ready")
	}
	split.expire() // too late: complete
	other.expire()
	if strings.Join(closed, ",") != "other user" {
		t.Fatal("closed: ", closed)
	}
	split.close(io.EOF)
	split.close(io.EOF)
	if strings.Join(closed, ",") != "other user,up,down" {
		t.Fatal("closed: ", closed)
	}
	if _, err := split.fetch(4); !errors.Is(err, net.ErrClosed) {
		t.Fatal("fetch from a closed pair: ", err)
	}
	if n := len(split.streams); n != 0 {
		t.Fatalf("%d streams remain", n)
	}
	serverSplits.access.Lock()
	defer serverSplits.access.Unlock()
	for key := range serverSplits.pending {
		if strings.HasPrefix(key, id) {
			t.Fatal("a pair remains")
		}
	}
}
