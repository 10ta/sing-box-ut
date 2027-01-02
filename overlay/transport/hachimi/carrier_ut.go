package hachimi

import (
	"context"
	"net"

	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// What a connection runs over, the same for its first socket, for port hopping
// and for the candidates of path selection.

// openCarrier opens one socket. The configured dialer decides between UDP and
// mambo. ctx ends with the offer for the first socket, with the connection for
// all later ones. No two attempts, candidates or directions share a socket.
func (c *Client) openCarrier(ctx context.Context, remote M.Socksaddr) (net.Conn, error) {
	return c.dialer.DialContext(ctx, N.NetworkUDP, remote)
}

// wrapCarrier puts FEC on a socket, once. Each is a FEC stream of its own (the
// server keeps one per source address); the client's figures start it measured.
// Without FEC the socket stays as it is, which lets quic-go see its descriptor.
func (c *Client) wrapCarrier(conn net.Conn) (net.Conn, *fecClientConn) {
	if !c.meowFEC {
		return conn, nil
	}
	wrapped := newFECClientConn(conn, c.meowPassword, &c.fecMemory, c.trace)
	wrapped.limiter = c.congestion.Limiter
	return wrapped, wrapped
}
