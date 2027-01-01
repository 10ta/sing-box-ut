package urltest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/common/urltest"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	N "github.com/sagernet/sing/common/network"
)

func newBoxUT(t *testing.T, ctx context.Context, link string) error {
	t.Helper()
	instance, err := box.New(box.Options{
		Context: ctx,
		Options: option.Options{
			Log:          &option.LogOptions{Disabled: true},
			Experimental: &option.ExperimentalOptions{UTURLTestURL: link},
		},
	})
	if err == nil {
		t.Cleanup(func() { instance.Close() })
	}
	return err
}

// A test without a URL goes to the configured one, a test with a URL to its own.
func TestDefaultLinkUT(t *testing.T) {
	var configured, explicit atomic.Int32
	count := func(counter *atomic.Int32) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			counter.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	configuredLink, explicitLink := count(&configured), count(&explicit)

	ctx := include.Context(context.Background())
	if err := newBoxUT(t, ctx, configuredLink); err != nil {
		t.Fatal(err)
	}
	if _, err := urltest.URLTest(ctx, "", N.SystemDialer); err != nil {
		t.Fatal(err)
	}
	if configured.Load() != 1 || explicit.Load() != 0 {
		t.Fatalf("no URL: configured %d, explicit %d requests", configured.Load(), explicit.Load())
	}
	if _, err := urltest.URLTest(ctx, explicitLink, N.SystemDialer); err != nil {
		t.Fatal(err)
	}
	if configured.Load() != 1 || explicit.Load() != 1 {
		t.Fatalf("own URL: configured %d, explicit %d requests", configured.Load(), explicit.Load())
	}

	// A reload in the same context, now without the option.
	if err := newBoxUT(t, ctx, ""); err != nil {
		t.Fatal(err)
	}
	if link := urltest.LinkUT(ctx, ""); link != "" {
		t.Fatalf("after a reload without the option: %q", link)
	}
}

func TestDefaultLinkInvalidUT(t *testing.T) {
	for _, link := range []string{"cp.cloudflare.com", "ftp://example.com", "https://", "http://[::1"} {
		if newBoxUT(t, include.Context(context.Background()), link) == nil {
			t.Errorf("%q accepted", link)
		}
	}
}
