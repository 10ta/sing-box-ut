package hachimi

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/sagernet/quic-go"
	qtls "github.com/sagernet/sing-quic"
	"github.com/sagernet/sing-quic/hysteria"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

func TestConnectionWindowDefault(t *testing.T) {
	for _, c := range []struct {
		options            qtls.QUICOptions
		stream, connection uint64
	}{
		{qtls.QUICOptions{}, 8 << 20, 48 << 20},
		{qtls.QUICOptions{StreamReceiveWindow: 1 << 20}, 1 << 20, 6 << 20},
		{qtls.QUICOptions{ConnectionReceiveWindow: 20 << 20}, 8 << 20, 20 << 20},
		{qtls.QUICOptions{StreamReceiveWindow: 1 << 20, ConnectionReceiveWindow: 2 << 20}, 1 << 20, 2 << 20},
	} {
		config := &quic.Config{InitialStreamReceiveWindow: hysteria.DefaultStreamReceiveWindow, MaxStreamReceiveWindow: hysteria.DefaultStreamReceiveWindow}
		applyQUICOptions(config, c.options)
		if config.InitialStreamReceiveWindow != c.stream || config.MaxStreamReceiveWindow != c.stream ||
			config.InitialConnectionReceiveWindow != c.connection || config.MaxConnectionReceiveWindow != c.connection {
			t.Errorf("%+v: stream %d-%d, connection %d-%d", c.options, config.InitialStreamReceiveWindow, config.MaxStreamReceiveWindow,
				config.InitialConnectionReceiveWindow, config.MaxConnectionReceiveWindow)
		}
	}
}

// Four downloads that nobody reads leave the connection usable with the
// default connection window, and end it with two and a half stream windows,
// quic-go's own ratio. The sender's trace then says that it lacks credit.
func TestStoppedDownloads(t *testing.T) {
	const stream, stopped = 256 << 10, 4
	for _, test := range []struct {
		name       string
		split      bool
		connection uint64
		stuck      bool
	}{
		{"default", false, 0, false},
		{"default split", true, 0, false},
		{"small", false, stream * 5 / 2, true},
		{"small split", true, stream * 5 / 2, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			logs := newTestLogger(t)
			server := startLoggedService(t, ctx, fecMode, sizeHandler{}, nil, "127.0.0.1:0", 200, false, logs, true)
			options := tracedOptions(t, ctx, fecMode, server, nil)
			options.QUICOptions = qtls.QUICOptions{StreamReceiveWindow: stream, ConnectionReceiveWindow: test.connection}
			if test.split {
				options.Download = &DownloadOptions{Dialer: N.SystemDialer, ServerAddress: server}
			}
			client := startClient(t, options)
			request := func(size int) net.Conn {
				t.Helper()
				conn, err := client.DialConn(ctx, M.ParseSocksaddr("size.test:80"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { conn.Close() })
				var header [4]byte
				binary.BigEndian.PutUint32(header[:], uint32(size))
				if _, err = conn.Write(header[:]); err != nil {
					t.Fatal(err)
				}
				return conn
			}
			var receiver *clientQUICConnection
			for range stopped {
				receiver = request(4 * stream).(*clientConn).receiver
			}
			want := uint64(stopped * stream)
			if test.stuck {
				want = test.connection
			}
			for deadline := time.Now().Add(10 * time.Second); receiver.quicConn.ConnectionStats().BytesReceived < want; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("the paused downloads took %d bytes of %d", receiver.quicConn.ConnectionStats().BytesReceived, want)
				}
			}
			const size = 8 * stream // the credit has to be renewed several times
			start := time.Now()
			conn := request(size)
			wait := 15 * time.Second
			if test.stuck {
				wait = 2 * time.Second
			}
			conn.SetReadDeadline(start.Add(wait))
			n, err := io.Copy(io.Discard, io.LimitReader(conn, size))
			if !test.stuck {
				if n != size {
					t.Fatalf("%d bytes of %d beside %d paused downloads: %v", n, size, stopped, err)
				}
				t.Logf("%d KiB beside %d paused downloads in %v", size>>10, stopped, time.Since(start).Round(time.Millisecond))
				return
			}
			if n == size || !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("%d bytes of %d, %v: the window was not too small", n, size, err)
			}
			for deadline := time.Now().Add(12 * time.Second); len(logs.matching(`trace: c=.* limit=\S*flow:\d\d`)) == 0; time.Sleep(50 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatalf("the server does not say what it waits for: %q", logs.matching(`trace: c=.*`))
				}
			}
		})
	}
}
