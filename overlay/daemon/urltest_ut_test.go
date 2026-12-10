package daemon

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestURLTestLinkUT(t *testing.T) {
	t.Parallel()
	withHeader := func(value string) context.Context {
		return metadata.NewIncomingContext(context.Background(), metadata.Pairs(urlTestLinkHeaderUT, value))
	}
	for _, testCase := range []struct {
		name    string
		ctx     context.Context
		want    string
		invalid bool
	}{
		{name: "no metadata", ctx: context.Background()},
		{name: "no header", ctx: metadata.NewIncomingContext(context.Background(), metadata.Pairs("accept-language", "en"))},
		{name: "empty", ctx: withHeader("  ")},
		{name: "https", ctx: withHeader("https://cp.cloudflare.com"), want: "https://cp.cloudflare.com"},
		{name: "http with path", ctx: withHeader(" http://example.com/generate_204 "), want: "http://example.com/generate_204"},
		{name: "no scheme", ctx: withHeader("cp.cloudflare.com"), invalid: true},
		{name: "other scheme", ctx: withHeader("ftp://example.com"), invalid: true},
		{name: "no host", ctx: withHeader("https://"), invalid: true},
		{name: "unparsable", ctx: withHeader("http://[::1"), invalid: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := urlTestLinkUT(testCase.ctx)
			if testCase.invalid {
				if status.Code(err) != codes.InvalidArgument {
					t.Fatalf("want InvalidArgument, got %v (link %q)", err, got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != testCase.want {
				t.Fatalf("got %q, want %q", got, testCase.want)
			}
		})
	}
}
