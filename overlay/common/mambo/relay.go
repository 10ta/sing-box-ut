package mambo

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"

	"github.com/sagernet/sing/common/buf"
	E "github.com/sagernet/sing/common/exceptions"
)

// A connection may live in another process, one with the rights it needs: the
// root process of the Android app. A pair of SOCK_SEQPACKET sockets joins the
// two; they keep the bounds of messages. The first byte of a message is its
// kind, so that none is empty: an empty one means that the other side is gone.
const (
	relayDatagram = iota
	relayLocal    // the outer endpoint, the first message of the serving side
	relayReason   // why the connection has ended, its last one
)

const (
	relayBuffer       = 1 + 64<<10
	relayHelloTimeout = 5 * time.Second

	// RelayDrain is the time there is, after the user has closed a connection,
	// to send what was written before.
	RelayDrain = time.Second
)

// Serve carries datagrams between conn and pipe until either ends, and closes
// both. What the user wrote before closing still goes out: the last datagram
// of QUIC says that the connection has ended, and without it the server keeps
// the connection until its idle timeout.
func Serve(conn *Conn, pipe net.Conn) {
	defer pipe.Close()
	defer conn.Close()
	_, err := pipe.Write(append([]byte{relayLocal}, conn.flow.Local.String()...))
	if err != nil {
		return
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		defer conn.Close()
		buffer := make([]byte, relayBuffer)
		for {
			n, err := pipe.Read(buffer)
			if errors.Is(err, syscall.ECONNRESET) {
				// Closed with datagrams unread on the other side. The system says
				// so once, before it hands over what is left.
				continue
			}
			if err != nil || n == 0 {
				return
			}
			if buffer[0] != relayDatagram {
				continue
			}
			_, err = conn.Write(buffer[1:n])
			if err != nil {
				return
			}
		}
	}()
	buffer := make([]byte, relayBuffer)
	buffer[0] = relayDatagram
	for {
		n, err := conn.Read(buffer[1:])
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				_, _ = pipe.Write(append([]byte{relayReason}, err.Error()...))
			}
			return
		}
		_, err = pipe.Write(buffer[:1+n])
		if err != nil {
			select {
			case <-drained:
			case <-time.After(RelayDrain):
			}
			return
		}
	}
}

// relayConn is the other end of Serve: a Conn, as far as its user can tell.
type relayConn struct {
	net.Conn
	flow    Flow
	onClose func()
	closing sync.Once

	access sync.Mutex // of what follows
	buffer []byte
	reason error
}

// NewRelayConn returns the connection that Serve carries through pipe. It
// owns the pipe. onClose is called once, when the user closes the connection.
func NewRelayConn(pipe net.Conn, remote netip.AddrPort, onClose func()) (net.Conn, error) {
	c := &relayConn{Conn: pipe, onClose: onClose, buffer: make([]byte, relayBuffer)}
	err := c.hello(remote)
	if err != nil {
		c.Close()
		return nil, E.Cause(err, "mambo: root process")
	}
	return c, nil
}

func (c *relayConn) hello(remote netip.AddrPort) error {
	err := c.SetReadDeadline(time.Now().Add(relayHelloTimeout))
	if err != nil {
		return err
	}
	n, err := c.Conn.Read(c.buffer)
	if err != nil {
		return err
	}
	if n == 0 || c.buffer[0] != relayLocal {
		return E.New("unexpected message")
	}
	local, err := netip.ParseAddrPort(string(c.buffer[1:n]))
	if err != nil {
		return err
	}
	c.flow = Flow{Local: local, Remote: remote}
	return c.SetReadDeadline(time.Time{})
}

func (c *relayConn) Read(p []byte) (int, error) {
	c.access.Lock()
	defer c.access.Unlock()
	for {
		if c.reason != nil {
			return 0, c.reason
		}
		n, err := c.Conn.Read(c.buffer)
		if errors.Is(err, io.EOF) || err == nil && n == 0 {
			c.reason = E.New("mambo: the root process has closed the connection")
			continue
		}
		if err != nil {
			return 0, err
		}
		switch c.buffer[0] {
		case relayDatagram:
			return copy(p, c.buffer[1:n]), nil
		case relayReason:
			c.reason = errors.New(string(c.buffer[1:n]))
		}
	}
}

func (c *relayConn) Write(p []byte) (int, error) {
	if len(p) >= relayBuffer {
		return len(p), nil // longer than any path takes: lost, as in Conn
	}
	message := buf.NewSize(1 + len(p))
	defer message.Release()
	_ = message.WriteByte(relayDatagram)
	_, _ = message.Write(p)
	_, err := c.Conn.Write(message.Bytes())
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *relayConn) Close() error {
	err := c.Conn.Close()
	c.closing.Do(func() {
		if c.onClose != nil {
			c.onClose()
		}
	})
	return err
}

func (c *relayConn) LocalAddr() net.Addr  { return net.UDPAddrFromAddrPort(c.flow.Local) }
func (c *relayConn) RemoteAddr() net.Addr { return net.UDPAddrFromAddrPort(c.flow.Remote) }
