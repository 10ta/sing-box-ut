package hachimi

import (
	"net"
	"net/netip"

	"github.com/sagernet/sing-box/transport/hachimi/congestion"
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

// pathLoss hands the remembered loss to the FEC layer, unless the client has
// reported one, and returns where to read the loss to remember.
func (s *serverSession[U]) pathLoss(speed *congestion.PathSpeed) func() uint32 {
	if s.fecConn == nil {
		return nil
	}
	if last := speed.Loss(); last != 0 {
		if stats, ok := s.fecConn.PeerStats(s.quicConn.RemoteAddr()); ok {
			share, _ := unpackLoss(last)
			stats.told.CompareAndSwap(0, packLoss(share, lossGuessFrames))
		}
	}
	return func() uint32 {
		if stats, ok := s.fecConn.PeerStats(s.quicConn.RemoteAddr()); ok {
			return stats.told.Load()
		}
		return 0
	}
}
