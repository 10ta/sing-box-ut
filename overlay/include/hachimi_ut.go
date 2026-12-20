//go:build with_quic

package include

import (
	"github.com/sagernet/sing-box/adapter/inbound"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/protocol/hachimi"
)

func registerHachimiInboundUT(registry *inbound.Registry) {
	hachimi.RegisterInbound(registry)
}

func registerHachimiOutboundUT(registry *outbound.Registry) {
	hachimi.RegisterOutbound(registry)
}
