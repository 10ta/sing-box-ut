package hachimi

import (
	"context"
	"net"

	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// The configured dialer owns the UDP/mambo choice. Never share the socket
// between attempts, candidates or directions. The caller owns its lifetime.
func (c *Client) openCarrier(ctx context.Context, remote M.Socksaddr) (net.Conn, error) {
	return c.dialer.DialContext(ctx, N.NetworkUDP, remote)
}

// Called after the handshake-specific FD policy or candidate buffer setup.
// Keep the concrete type when FEC is off: don't hide syscall.Conn for GSO.
func (c *Client) wrapCarrier(conn net.Conn) (net.Conn, *fecClientConn) {
	if !c.meowFEC {
		return conn, nil
	}
	wrapped := newFECClientConn(conn, c.meowPassword, &c.fecMemory, c.trace)
	wrapped.limiter = c.congestion.Limiter
	return wrapped, wrapped
}
