package mambo

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	"github.com/sagernet/sing/common/logger"

	"github.com/stretchr/testify/require"
)

type establishedLogger struct {
	logger.ContextLogger
	established chan struct{}
}

func (l *establishedLogger) Info(args ...any) {
	select {
	case l.established <- struct{}{}:
	default:
	}
}

// TestLiveHandshake shows that this system's link sends, receives and keeps
// the TCP stack out of it. MAMBO_LIVE names any TCP server: to one, Mimic's
// handshake is a TCP handshake. Needs the rights of the link. CI runs it on
// Windows, where no Mimic exists to test with.
func TestLiveHandshake(t *testing.T) {
	server := os.Getenv("MAMBO_LIVE")
	if server == "" {
		t.Skip("set MAMBO_LIVE=host:port of a TCP server")
	}
	route, err := net.Dial("udp4", server)
	require.NoError(t, err)
	defer route.Close()
	rawConn, err := route.(*net.UDPConn).SyscallConn()
	require.NoError(t, err)
	log := &establishedLogger{logger.NOP(), make(chan struct{}, 1)}
	for range 3 { // one after the other: everything is given back
		conn, err := Dial(Options{
			Logger: log,
			Route:  rawConn,
			Local:  route.LocalAddr().(*net.UDPAddr).AddrPort().Addr(),
			Remote: route.RemoteAddr().(*net.UDPAddr).AddrPort(),
			MTU:    1500,
		})
		require.NoError(t, err)
		_, err = conn.Write([]byte("not TLS\r\n\r\n"))
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		select {
		case <-log.established:
		case <-conn.done:
			t.Error(conn.err)
		case <-ctx.Done():
			t.Error("no answer")
		}
		cancel()
		require.NoError(t, conn.Close())
	}
}
