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

// urlTestLinkUT returns the test URL the caller asked for, or "" (the kernel's
// default, as upstream) when the header is absent or empty.
func urlTestLinkUT(ctx context.Context) (string, error) {
	requestMetadata, loaded := metadata.FromIncomingContext(ctx)
	if !loaded {
		return "", nil
	}
	values := requestMetadata.Get(urlTestLinkHeaderUT)
	if len(values) == 0 {
		return "", nil
	}
	link := strings.TrimSpace(values[0])
	if link == "" {
		return "", nil
	}
	linkURL, err := url.Parse(link)
	if err != nil || (linkURL.Scheme != "http" && linkURL.Scheme != "https") || linkURL.Hostname() == "" {
		return "", status.Error(codes.InvalidArgument, "invalid URL test link: "+link)
	}
	return link, nil
}
