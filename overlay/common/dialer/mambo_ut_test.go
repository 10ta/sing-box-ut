package dialer

import (
	"context"
	"net"
	"testing"

	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/bufio"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"

	"github.com/stretchr/testify/require"
)

func TestMamboDialer(t *testing.T) {
	plain, err := New(context.Background(), option.DialerOptions{}, false)
	require.NoError(t, err)
	require.IsType(t, &DefaultDialer{}, plain, "nothing changes without the option")

	dialer, err := New(context.Background(), option.DialerOptions{Mambo: true}, false)
	require.NoError(t, err)
	require.IsType(t, &mamboDialer{}, dialer)

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	conn, err := dialer.DialContext(context.Background(), N.NetworkTCP, M.SocksaddrFromNet(listener.Addr()))
	require.NoError(t, err, "TCP is left alone")
	conn.Close()

	_, err = dialer.ListenPacket(context.Background(), M.Socksaddr{})
	require.ErrorContains(t, err, "one server only")

	_, err = New(context.Background(), option.DialerOptions{Mambo: true, Detour: option.OutboundReference{Tag: "other"}}, false)
	require.Error(t, err)
}

func TestMamboPacketConnDestination(t *testing.T) {
	near, far := net.Pipe()
	defer near.Close()
	defer far.Close()
	server := M.ParseSocksaddr("198.51.100.20:27031")
	conn := &mamboPacketConn{bufio.NewUnbindPacketConnWithAddr(near, server), server}
	_, err := conn.WriteTo([]byte("x"), M.ParseSocksaddr("198.51.100.21:27031").UDPAddr())
	require.Error(t, err)
	go far.Read(make([]byte, 1))
	_, err = conn.WriteTo([]byte("x"), server.UDPAddr())
	require.NoError(t, err)
}
