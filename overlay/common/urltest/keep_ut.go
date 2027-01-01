package urltest

import (
	"context"

	"github.com/sagernet/sing-anytls"
	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-mux"
	"github.com/sagernet/sing-snell"
)

// ContextWithKeepSessionUT has a URL test leave the outbound's connection
// open for the next one. URLTest does so for its own first request only: of
// an outbound no route uses, which is told to close idle connections, the
// second one closes it.
func ContextWithKeepSessionUT(ctx context.Context) context.Context {
	ctx = adapter.ContextWithKeepSession(ctx)
	ctx = mux.ContextWithKeepSession(ctx)
	ctx = anytls.ContextWithKeepSession(ctx)
	ctx = contextWithQUICKeepSession(ctx)
	return snell.ContextWithKeepSession(ctx)
}
