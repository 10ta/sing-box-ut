//go:build linux

package mambo

import (
	"bytes"
	"net"
	"net/netip"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// seqpacketPair returns what joins the app and its root process.
func seqpacketPair(t *testing.T) (net.Conn, net.Conn) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	require.NoError(t, err)
	var conns [2]net.Conn
	for i, fd := range fds {
		file := os.NewFile(uintptr(fd), "pair")
		conns[i], err = net.FileConn(file)
		require.NoError(t, err)
		require.NoError(t, file.Close())
	}
	return conns[0], conns[1]
}

func newRelay(t *testing.T, mode string) (*memoryLink, *Conn, net.Conn, chan struct{}) {
	link, conn := newMemoryLink(t, mode)
	server, client := seqpacketPair(t)
	served := make(chan struct{})
	go func() {
		Serve(conn, server)
		close(served)
	}()
	relayed, err := NewRelayConn(client, link.remote, nil)
	require.NoError(t, err)
	t.Cleanup(func() { relayed.Close() })
	return link, conn, relayed, served
}

func waitServed(t *testing.T, served chan struct{}) {
	t.Helper()
	select {
	case <-served:
	case <-time.After(5 * time.Second):
		t.Fatal("the serving side does not end")
	}
}

func TestRelayEcho(t *testing.T) {
	link, conn, relayed, served := newRelay(t, "")
	require.Equal(t, conn.LocalAddr().String(), relayed.LocalAddr().String())
	require.Equal(t, conn.RemoteAddr().String(), relayed.RemoteAddr().String())
	for _, size := range []int{100, 0, 1, 2, 12, 13, 1200, 1460} {
		echo(t, relayed, payload(size))
	}
	n, err := relayed.Write(make([]byte, 70000))
	require.NoError(t, err)
	require.Equal(t, 70000, n)
	require.NoError(t, relayed.SetReadDeadline(time.Now().Add(20*time.Millisecond)))
	_, err = relayed.Read(make([]byte, 100))
	require.ErrorIs(t, err, os.ErrDeadlineExceeded)
	echo(t, relayed, payload(20))

	require.NoError(t, relayed.Close())
	waitServed(t, served)
	link.access.Lock()
	defer link.access.Unlock()
	require.Equal(t, 1, link.resets, "the server is told")
}

// What was written before Close reaches the server before the reset, also when
// answers are left unread: the last datagram is the one that ends QUIC.
func TestRelayCloseSendsTheRest(t *testing.T) {
	const count = 20
	for round := range 200 {
		link, _, relayed, served := newRelay(t, "")
		echo(t, relayed, payload(100))
		for range count {
			_, err := relayed.Write(payload(50))
			require.NoError(t, err)
		}
		require.NoError(t, relayed.Close())
		waitServed(t, served)
		link.access.Lock()
		echoed, resets := link.echoed, link.resets
		link.access.Unlock()
		require.Equal(t, 1+count, echoed, "round %d", round)
		require.Equal(t, 1, resets)
	}
}

func TestRelayBurst(t *testing.T) {
	_, _, relayed, _ := newRelay(t, "")
	echo(t, relayed, payload(10))
	const count = 1000 // less than what waits for Read
	go func() {
		for range count {
			_, _ = relayed.Write(payload(1200))
		}
	}()
	buffer := make([]byte, 2048)
	require.NoError(t, relayed.SetReadDeadline(time.Now().Add(10*time.Second)))
	for range count {
		n, err := relayed.Read(buffer)
		require.NoError(t, err)
		require.True(t, bytes.Equal(payload(1200), buffer[:n]))
	}
}

func TestRelayReason(t *testing.T) {
	_, _, relayed, served := newRelay(t, "refusing")
	_, err := relayed.Write(payload(10))
	require.NoError(t, err)
	for range 2 {
		_, err = relayed.Read(make([]byte, 100))
		require.ErrorContains(t, err, "no Mimic guards that port")
	}
	waitServed(t, served)
}

func TestRelayServerGone(t *testing.T) {
	server, client := seqpacketPair(t)
	_, err := server.Write(append([]byte{relayLocal}, "192.0.2.10:50000"...))
	require.NoError(t, err)
	closed := 0
	relayed, err := NewRelayConn(client, netip.MustParseAddrPort("198.51.100.20:27031"), func() { closed++ })
	require.NoError(t, err)
	require.NoError(t, server.Close())
	_, err = relayed.Read(make([]byte, 100))
	require.ErrorContains(t, err, "root process")
	require.NoError(t, relayed.Close())
	_ = relayed.Close()
	require.Equal(t, 1, closed)
}
