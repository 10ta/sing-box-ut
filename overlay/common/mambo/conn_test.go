package mambo

import (
	"bytes"
	"net"
	"net/netip"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sagernet/sing-box/common/mambo/mimictest"
	"github.com/sagernet/sing/common/logger"

	"github.com/stretchr/testify/require"
)

// memoryLink leads to a server in memory that echoes every datagram.
type memoryLink struct {
	address, remote netip.AddrPort
	inbound         chan received
	done            chan struct{}

	access sync.Mutex
	peer   *mimictest.Peer
	mode   string // "", "silent", "refusing", "failing" or "narrow"
	resets int
	sent   int
	echoed int // datagrams that reached the server before a reset
	skew   time.Duration
}

func newMemoryLink(t *testing.T, mode string) (*memoryLink, *Conn) {
	return newLoggedLink(t, mode, logger.NOP())
}

func newLoggedLink(t *testing.T, mode string, log logger.Logger) (*memoryLink, *Conn) {
	l := &memoryLink{
		address: netip.MustParseAddrPort("192.0.2.10:50000"),
		remote:  netip.MustParseAddrPort("198.51.100.20:27031"),
		inbound: make(chan received, 4096),
		done:    make(chan struct{}),
		mode:    mode,
	}
	l.peer = mimictest.NewPeer(l.remote, l.address)
	started := time.Now()
	conn, err := newConn(Options{Logger: log, Remote: l.remote}, l, func() time.Duration {
		l.access.Lock()
		defer l.access.Unlock()
		return time.Since(started) + l.skew
	}, 10*time.Millisecond)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	return l, conn
}

func (l *memoryLink) local() netip.AddrPort { return l.address }
func (l *memoryLink) mtu() int              { return 1500 }

func (l *memoryLink) send(frame []byte) error {
	l.access.Lock()
	defer l.access.Unlock()
	l.sent++
	segment := bytes.Clone(frame[Headroom:])
	if segment[13]&RST != 0 {
		l.resets++
	}
	switch l.mode {
	case "silent":
		return nil
	case "failing":
		return syscall.ENOBUFS
	case "narrow":
		return errTooBig
	case "refusing": // the answer of a TCP stack with nobody listening
		w, _ := mimictest.Read(l.address.Addr(), l.remote.Addr(), segment)
		if w.Flags&RST == 0 {
			l.inbound <- received{tcp: mimictest.Wire{Src: l.remote, Dst: l.address, Ack: w.Seq + 1, Flags: RST | ACK}.Bytes()}
		}
		return nil
	}
	replies, datagram := l.peer.Receive(segment)
	for _, reply := range replies {
		l.inbound <- received{tcp: reply}
	}
	if datagram != nil {
		if l.resets == 0 {
			l.echoed++
		}
		l.inbound <- received{tcp: l.peer.Send(datagram)}
	}
	return nil
}

func (l *memoryLink) receive(handle func(received)) error {
	for {
		select {
		case r := <-l.inbound:
			handle(r)
		case <-l.done:
			return nil
		}
	}
}

func (l *memoryLink) close() error {
	close(l.done)
	return nil
}

func echo(t *testing.T, conn net.Conn, datagram []byte) {
	t.Helper()
	n, err := conn.Write(datagram)
	require.NoError(t, err)
	require.Equal(t, len(datagram), n)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	buffer := make([]byte, 2048)
	n, err = conn.Read(buffer)
	require.NoError(t, err)
	require.True(t, bytes.Equal(datagram, buffer[:n]), "%d bytes came back as %d", len(datagram), n)
}

func TestConnEcho(t *testing.T) {
	l, conn := newMemoryLink(t, "")
	require.Zero(t, l.sent, "Dial must not send")
	for _, size := range []int{100, 0, 1, 2, 11, 12, 13, 1200, 1460} {
		echo(t, conn, payload(size))
	}
	require.Equal(t, "192.0.2.10:50000", conn.LocalAddr().String())
	require.Equal(t, "198.51.100.20:27031", conn.RemoteAddr().String())
	require.IsType(t, &net.UDPAddr{}, conn.LocalAddr())
}

func TestConnOversize(t *testing.T) {
	_, conn := newMemoryLink(t, "")
	echo(t, conn, payload(10))
	n, err := conn.Write(payload(1461))
	require.NoError(t, err, "a UDP socket's user takes an error for a dead path")
	require.Equal(t, 1461, n)
	echo(t, conn, payload(20)) // the next answer is not that of the long one
}

func TestConnRefused(t *testing.T) {
	_, conn := newMemoryLink(t, "refusing")
	_, err := conn.Write(payload(10))
	require.NoError(t, err)
	_, err = conn.Read(make([]byte, 100))
	require.ErrorContains(t, err, "no Mimic guards that port")
	_, err = conn.Write(payload(10))
	require.ErrorContains(t, err, "no Mimic guards that port")
}

func TestConnNoAnswer(t *testing.T) {
	l, conn := newMemoryLink(t, "silent")
	_, err := conn.Write(payload(10))
	require.NoError(t, err)
	for range 4 { // less than what counts as sleep each time
		l.access.Lock()
		l.skew += 2100 * time.Millisecond
		l.access.Unlock()
		time.Sleep(50 * time.Millisecond)
	}
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, err = conn.Read(make([]byte, 100))
	require.ErrorContains(t, err, "no answer from 198.51.100.20:27031")
}

func TestConnDeadlineAndClose(t *testing.T) {
	l, conn := newMemoryLink(t, "")
	echo(t, conn, payload(10))
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(20*time.Millisecond)))
	_, err := conn.Read(make([]byte, 100))
	require.ErrorIs(t, err, os.ErrDeadlineExceeded)
	require.NoError(t, conn.SetReadDeadline(time.Time{}))
	read := make(chan error, 1)
	go func() {
		_, err := conn.Read(make([]byte, 100))
		read <- err
	}()
	time.Sleep(10 * time.Millisecond)
	require.NoError(t, conn.Close())
	require.NoError(t, conn.Close())
	require.ErrorIs(t, <-read, net.ErrClosed)
	_, err = conn.Write(payload(10))
	require.ErrorIs(t, err, net.ErrClosed)
	l.access.Lock()
	defer l.access.Unlock()
	require.Equal(t, 1, l.resets, "the server is told")
}

// The server forgets connections when its Mimic restarts, and may do so while
// this machine sleeps.
func TestConnOpensAgain(t *testing.T) {
	l, conn := newMemoryLink(t, "")
	echo(t, conn, payload(10))
	l.access.Lock()
	l.skew += time.Minute
	l.peer = mimictest.NewPeer(l.remote, l.address)
	l.access.Unlock()
	// A datagram sent before the connection notices is lost, as one of UDP.
	require.Eventually(t, func() bool {
		l.access.Lock()
		defer l.access.Unlock()
		return l.resets == 1
	}, 5*time.Second, 5*time.Millisecond, "the old connection is given up")
	echo(t, conn, payload(20))
}

func TestConnMergedSegments(t *testing.T) {
	l, conn := newMemoryLink(t, "")
	echo(t, conn, payload(10))
	l.access.Lock()
	first, second := l.peer.Send(payload(1300)), l.peer.Send(payload(700))
	merged := append(bytes.Clone(first), second[HeaderLen:]...)
	l.access.Unlock()
	l.inbound <- received{tcp: bytes.Clone(merged), verified: true} // bounds unknown
	l.inbound <- received{tcp: merged, verified: true, segmentSize: 1300}
	buffer := make([]byte, 2048)
	for _, size := range []int{1300, 700} {
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
		n, err := conn.Read(buffer)
		require.NoError(t, err)
		require.True(t, bytes.Equal(payload(size), buffer[:n]))
	}
}

func TestConnConcurrentUse(t *testing.T) {
	_, conn := newMemoryLink(t, "")
	echo(t, conn, payload(10))
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			for range 200 {
				_, _ = conn.Write(payload(500))
			}
		})
	}
	buffer := make([]byte, 2048)
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(10*time.Second)))
	for range 800 {
		n, err := conn.Read(buffer)
		require.NoError(t, err)
		require.True(t, bytes.Equal(payload(500), buffer[:n]))
	}
	group.Wait()
}
