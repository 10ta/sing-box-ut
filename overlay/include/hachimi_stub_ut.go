//go:build !with_quic

package include

import (
	"context"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/inbound"
	"github.com/sagernet/sing-box/adapter/outbound"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
)

func registerHachimiInboundUT(registry *inbound.Registry) {
	inbound.Register[option.HachimiInboundOptions](registry, C.TypeHachimi, func(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, options option.HachimiInboundOptions) (adapter.Inbound, error) {
		return nil, C.ErrQUICNotIncluded
	})
}

func registerHachimiOutboundUT(registry *outbound.Registry) {
	outbound.Register[option.HachimiOutboundOptions](registry, C.TypeHachimi, func(ctx context.Context, router adapter.Router, logger log.ContextLogger, tag string, options option.HachimiOutboundOptions) (adapter.Outbound, error) {
		return nil, C.ErrQUICNotIncluded
	})
}
