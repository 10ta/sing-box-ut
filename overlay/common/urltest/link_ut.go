package urltest

import (
	"context"
	"net/url"

	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/service"
)

// defaultLinkUT is experimental.ut_urltest_url: the URL of every test whose
// caller names none. The Android and Windows clients send only the node's tag,
// so this is the one place that reaches all of them.
type defaultLinkUT struct {
	link string
}

// ContextWithLinkUT registers link as the default of this instance. An empty
// one is registered too: a reload may reuse the registry of an instance that
// had one.
func ContextWithLinkUT(ctx context.Context, link string) (context.Context, error) {
	if link != "" {
		linkURL, err := url.Parse(link)
		if err != nil || (linkURL.Scheme != "http" && linkURL.Scheme != "https") || linkURL.Hostname() == "" {
			return nil, E.New("ut_urltest_url: not an http(s) URL: ", link)
		}
	}
	return service.ContextWithPtr(ctx, &defaultLinkUT{link: link}), nil
}

// LinkUT returns link, or the configured default when it is empty; "" when
// there is neither, which leaves upstream's.
func LinkUT(ctx context.Context, link string) string {
	if link != "" {
		return link
	}
	if configured := service.PtrFromContext[defaultLinkUT](ctx); configured != nil {
		return configured.link
	}
	return ""
}
