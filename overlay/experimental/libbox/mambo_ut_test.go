//go:build linux

package libbox

import (
	"bytes"
	"net"
	"os"
	"testing"
	"time"

	"github.com/sagernet/sing-box/common/mambo"
	"github.com/sagernet/sing/common/logger"

	"github.com/stretchr/testify/require"
)

// rootPlatform does what the app does with its root process: it hands over
// the options and the handler.
type rootPlatform struct {
	PlatformInterface
}

func (rootPlatform) CreateAutoRedirect(options []byte, handler AutoRedirectHandler) (AutoRedirectSession, error) {
	return NewAutoRedirectService(options, handler)
}

func TestMamboLeavesAutoRedirectAlone(t *testing.T) {
	for _, content := range []string{`{"interface_name":"tun0","table_name":"sing-box","redirect_port":1}`, `{`} {
		session, err := newMamboService([]byte(content), nil)
		require.NoError(t, err)
		require.Nil(t, session)
	}
}

// TestMamboThroughRoot needs root and MAMBO_ECHO=host:port, a UDP server behind
// Mimic that returns datagrams reversed: test/mambo/interop.py runs it.
func TestMamboThroughRoot(t *testing.T) {
	server := os.Getenv("MAMBO_ECHO")
	if server == "" {
		t.Skip("set MAMBO_ECHO")
	}
	route, err := net.Dial("udp", server)
	require.NoError(t, err)
	defer route.Close()
	rawConn, err := route.(*net.UDPConn).SyscallConn()
	require.NoError(t, err)
	platform := &platformInterfaceWrapper{iif: rootPlatform{}}
	for range 3 { // one after the other: everything is given back
		conn, err := platform.DialMambo(mambo.Options{
			Logger: logger.NOP(),
			Route:  rawConn,
			Local:  route.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap(),
			Remote: route.RemoteAddr().(*net.UDPAddr).AddrPort(),
			MTU:    1500,
		})
		require.NoError(t, err)
		require.NotEqual(t, route.LocalAddr().String(), conn.LocalAddr().String())
		buffer := make([]byte, 2048)
		for size := range 1441 {
			datagram := bytes.Repeat([]byte{byte(size)}, size)
			if size > 0 {
				datagram[0] = ^datagram[0]
			}
			_, err = conn.Write(datagram)
			require.NoError(t, err)
			require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
			n, err := conn.Read(buffer)
			require.NoError(t, err)
			require.Equal(t, size, n)
			if size > 0 {
				require.Equal(t, datagram[0], buffer[size-1])
			}
		}
		require.NoError(t, conn.Close())
	}
}
