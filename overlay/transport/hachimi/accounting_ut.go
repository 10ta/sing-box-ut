package hachimi

import (
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	M "github.com/sagernet/sing/common/metadata"
)

// The limiter already includes 28 bytes for IPv4 + UDP. Account for the
// larger IPv6 header and Gecko's short-header salt on a per-peer copy. The
// limiter itself remains shared. Meow's overhead is set by configureMeow.
func pathCongestion(options congestion.Options, peer M.Socksaddr, gecko bool) congestion.Options {
	if peer.Unwrap().IsIPv6() {
		options.DatagramOverhead += 20
	}
	if gecko {
		options.DatagramOverhead += salamanderSaltLen
	}
	return options
}
