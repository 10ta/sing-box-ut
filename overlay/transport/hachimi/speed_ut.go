package hachimi

import (
	"net"
	"net/netip"

	M "github.com/sagernet/sing/common/metadata"
)

// speedPlace is a user at an address: another network has another address, and
// with it speeds of its own.
type speedPlace[U comparable] struct {
	user    U
	network netip.Prefix
}

// placeOf is the address without the port; of IPv6 the /64, as the rest of it
// changes on the same network.
func placeOf(addr net.Addr) netip.Prefix {
	ip := M.SocksaddrFromNet(addr).Unwrap().Addr
	bits := ip.BitLen()
	if ip.Is6() {
		bits = 64
	}
	prefix, _ := ip.Prefix(bits)
	return prefix
}
