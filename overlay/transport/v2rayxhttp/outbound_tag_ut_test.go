package v2rayxhttp

import (
	"context"
	"testing"

	"github.com/sagernet/sing-box/adapter"
)

// The warnings of a node name it: by the tag upstream's box.New puts into the
// build context, unless ContextWithOutboundTag set one.
func TestOutboundTagFromContext(t *testing.T) {
	ctx := context.Background()
	if tag := adapter.OutboundTagFromContext(ctx); tag != "" {
		t.Errorf("no tag set: %q", tag)
	}
	ctx = adapter.WithContext(ctx, &adapter.InboundContext{Outbound: "upstream"})
	if tag := adapter.OutboundTagFromContext(ctx); tag != "upstream" {
		t.Errorf("tag of box.New: %q", tag)
	}
	ctx = adapter.ContextWithOutboundTag(ctx, "node")
	if tag := adapter.OutboundTagFromContext(ctx); tag != "node" {
		t.Errorf("tag of ContextWithOutboundTag: %q", tag)
	}
}
