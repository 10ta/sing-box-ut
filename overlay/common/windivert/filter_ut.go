package windivert

import (
	"net/netip"

	E "github.com/sagernet/sing/common/exceptions"
)

// InboundTCP matches what src sends to dst: the incoming half of one TCP
// connection.
func InboundTCP(src, dst netip.AddrPort) (*Filter, error) {
	if !src.IsValid() || !dst.IsValid() {
		return nil, E.New("windivert: filter: invalid address port")
	}
	if src.Addr().Is4() != dst.Addr().Is4() {
		return nil, E.New("windivert: filter: mixed IPv4/IPv6")
	}
	f, err := InboundTCPPortRange([]netip.Addr{dst.Addr()}, dst.Port(), dst.Port())
	if err != nil {
		return nil, err
	}
	if src.Addr().Is4() {
		f.add(fieldIPSrcAddr, testEQ, argIPv4(src.Addr()))
	} else {
		f.add(fieldIPv6SrcAddr, testEQ, argIPv6(src.Addr()))
	}
	f.add(fieldTCPSrcPort, testEQ, argUint32(uint32(src.Port())))
	return f, nil
}
