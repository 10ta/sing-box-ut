package daemon

import (
	"context"
	"net/url"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// urlTestLinkHeaderUT carries the dashboard's test URL with a URLTest call.
// A header instead of a URLTestRequest field: a proto field would put the
// regenerated started_service.pb.go into the patch, and that conflicts with
// every proto change upstream makes. Read the way locale.go reads accept-language.
const urlTestLinkHeaderUT = "x-ut-urltest-url"

// headerUT returns a header of the call, trimmed; "" when it is absent.
func headerUT(ctx context.Context, name string) string {
	requestMetadata, _ := metadata.FromIncomingContext(ctx)
	values := requestMetadata.Get(name)
	if len(values) == 0 {
		return ""
	}
	return strings.TrimSpace(values[0])
}

// urlTestLinkUT returns the test URL the caller asked for, or "" (the kernel's
// default, as upstream) when the header is absent or empty.
func urlTestLinkUT(ctx context.Context) (string, error) {
	link := headerUT(ctx, urlTestLinkHeaderUT)
	if link == "" {
		return "", nil
	}
	linkURL, err := url.Parse(link)
	if err != nil || (linkURL.Scheme != "http" && linkURL.Scheme != "https") || linkURL.Hostname() == "" {
		return "", status.Error(codes.InvalidArgument, "invalid URL test link: "+link)
	}
	return link, nil
}
