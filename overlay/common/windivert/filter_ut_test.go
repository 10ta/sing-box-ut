package windivert

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInboundTCP(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		src, dst         string
		flags            uint64
		srcAddr, dstAddr uint16
	}{
		{"198.51.100.20:27031", "192.0.2.10:50000", filterFlagInbound | filterFlagIP, fieldIPSrcAddr, fieldIPDstAddr},
		{"[2001:db8::20]:27031", "[2001:db8::10]:50000", filterFlagInbound | filterFlagIPv6, fieldIPv6SrcAddr, fieldIPv6DstAddr},
	} {
		src, dst := netip.MustParseAddrPort(c.src), netip.MustParseAddrPort(c.dst)
		f, err := InboundTCP(src, dst)
		require.NoError(t, err)
		require.Equal(t, c.flags, f.flags)
		arg := argIPv4
		if src.Addr().Is6() {
			arg = argIPv6
		}
		require.Contains(t, f.insts, filterInst{field: c.srcAddr, test: testEQ, arg: arg(src.Addr())})
		require.Contains(t, f.insts, filterInst{field: fieldTCPSrcPort, test: testEQ, arg: argUint32(27031)})
		require.Contains(t, f.insts, filterInst{field: fieldTCPDstPort, test: testGEQ, arg: argUint32(50000)})
		require.Contains(t, f.insts, filterInst{field: fieldTCPDstPort, test: testLEQ, arg: argUint32(50000)})
		// the one address of ours: tested last, alone
		require.Equal(t, []filterInst{{field: c.dstAddr, test: testEQ, arg: arg(dst.Addr())}}, f.anyInsts)
	}
	_, err := InboundTCP(netip.MustParseAddrPort("198.51.100.20:1"), netip.MustParseAddrPort("[2001:db8::10]:1"))
	require.Error(t, err)
}
