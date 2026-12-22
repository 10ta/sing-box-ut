package hachimi

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

func TestStallLog(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := startService(t, ctx, testObfsMode{})
	logs := newTestLogger(t)
	client, err := NewClient(ClientOptions{
		Context:       ctx,
		Dialer:        N.SystemDialer,
		Logger:        logs,
		Trace:         true,
		ServerAddress: server,
		Password:      testPassword,
		TLSConfig:     clientTLS(t, ctx),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseWithError(io.EOF)
	checkEcho(t, ctx, client)
	if logs.has("stall:", "stream") {
		t.Fatal("a prompt echo was logged as a stall")
	}
	client.connAccess.Lock()
	conn := client.conn
	client.connAccess.Unlock()
	if conn == nil || conn.watch == nil {
		t.Fatal("no connection watch")
	}
	destination := M.ParseSocksaddr("example.com:443")

	// The server replied 4 s after the request, and data came with the reply.
	slow := streamWait{watch: conn.watch}
	slow.wrote(time.Now().Add(-4 * time.Second))
	slow.replied(destination, true, "")
	slow.received(destination)
	if !logs.has("stall: stream to example.com:443: server reply after 4", "(ok); connection over the last") {
		t.Fatal("slow server reply not logged")
	}
	if !logs.has("stall: stream to example.com:443: data 4", "(the request; server reply after 4") {
		t.Fatal("slow first data not logged")
	}

	// Closed while still waiting for the reply.
	stuck := streamWait{watch: conn.watch}
	stuck.wrote(time.Now().Add(-5 * time.Second))
	stuck.closed(destination)
	if !logs.has("stall: stream to example.com:443: closed 5", "(no server reply yet)") {
		t.Fatal("stream closed while waiting not logged")
	}

	// Answered within streamSlowAfter: nothing.
	prompt := streamWait{watch: conn.watch}
	prompt.wrote(time.Now())
	prompt.replied(M.ParseSocksaddr("prompt.example:443"), true, "")
	prompt.received(M.ParseSocksaddr("prompt.example:443"))
	prompt.closed(M.ParseSocksaddr("prompt.example:443"))
	if logs.has("stall:", "prompt.example") {
		t.Fatal("a prompt answer was logged")
	}

	// Without a logger every call is a no-op.
	var none streamWait
	none.wrote(time.Now().Add(-time.Minute))
	none.replied(destination, false, "x")
	none.received(destination)
	none.closed(destination)
	var watch *connWatch
	watch.setSender(nil)
}

func TestConnWatchSince(t *testing.T) {
	w := &connWatch{}
	base := time.Now()
	for i := range connSamples + 10 {
		w.samples[w.next] = connSample{at: base.Add(time.Duration(i) * time.Second)}
		w.next = (w.next + 1) % connSamples
		w.count = min(w.count+1, connSamples)
	}
	if got := w.since(base.Add(100*time.Second + 500*time.Millisecond)).at; !got.Equal(base.Add(100 * time.Second)) {
		t.Fatalf("since 100.5 s: got %v", got.Sub(base))
	}
	// Older than every kept sample: the oldest kept (10 s, the first 10 were overwritten).
	if got := w.since(base).at; !got.Equal(base.Add(10 * time.Second)) {
		t.Fatalf("since 0 s: got %v", got.Sub(base))
	}
}

// Hold a real upload in QUIC flow control by not reading at the server.
// The wait for data and the write duration are independent diagnostics.
type pauseReader struct {
	echoHandler
	resume chan struct{}
}

func (h pauseReader) NewConnectionEx(ctx context.Context, c net.Conn, _ M.Socksaddr, _ M.Socksaddr, _ N.CloseHandlerFunc) {
	go func() {
		defer c.Close()
		select {
		case <-h.resume:
		case <-ctx.Done():
			return
		}
		_, _ = io.Copy(io.Discard, c)
	}()
}

func TestPendingUpload(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		name := "default"
		if enabled {
			name = "path-selection"
		}
		t.Run(name, func(t *testing.T) { testPendingUpload(t, enabled) })
	}
}

func testPendingUpload(t *testing.T, selection bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h := pauseReader{resume: make(chan struct{})}
	server := startTestService(t, ctx, testObfsMode{}, h, nil)
	logs := newTestLogger(t)
	client, err := NewClient(ClientOptions{
		Context: ctx, Dialer: N.SystemDialer, Logger: logs, Trace: true, ServerAddress: server, Password: testPassword, TLSConfig: clientTLS(t, ctx),
		PathSelection: PathSelectionOptions{Enabled: selection, Candidates: 1, Margin: time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseWithError(io.EOF)
	conn, err := client.DialConn(ctx, M.ParseSocksaddr("upload.test:80"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err = conn.SetWriteDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := conn.Write(make([]byte, 9<<20)); done <- err }()
	deadline := time.After(9 * time.Second)
	for !logs.has("stall: TCP write pending to upload.test:80", "QUIC tx") {
		select {
		case err := <-done:
			t.Fatalf("upload ended before diagnostic: %v", err)
		case <-deadline:
			t.Fatal("no live pending-write report")
		case <-time.After(50 * time.Millisecond):
		}
	}
	close(h.resume)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if !logs.has("stall: TCP write finished to upload.test:80", "9437184/9437184 B") {
		t.Fatal("no completed-write report")
	}
	watch := conn.(*clientConn).wait.watch
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	watch.access.Lock()
	defer watch.access.Unlock()
	if len(watch.streams) != 0 {
		t.Fatal("closed stream retained by sampler")
	}
}
