//go:build linux

package tlsspoof

import "net/netip"

// InheritRouting makes a socket take the routes of another one: it copies
// the interface that is bound to and the routing mark, and binds to src.
func InheritRouting(socket, from int, src netip.AddrPort) error {
	return inheritRouting(socket, from, src)
}
