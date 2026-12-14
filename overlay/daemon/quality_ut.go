package daemon

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/sagernet/sing-box/protocol/group"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
)

// urlTestSamplesHeaderUT asks a URLTest call for a quality test: that many
// requests per member instead of one (protocol/group/quality_ut.go). A header
// for the same reason as urlTestLinkHeaderUT.
const urlTestSamplesHeaderUT = "x-ut-urltest-samples"

// qualityFieldUT is the GroupItem field that carries a member's last quality
// test to the dashboard: an extra field on the wire, not in the proto. Other
// clients skip it as an unknown field; protobuf-es keeps it in $unknown, where
// the dashboard reads it (dashboard/overlay/src/ut/quality.ts). A proto field
// would put the regenerated started_service.pb.go into a patch, and response
// headers do not reach the dashboard inside the desktop client.
const qualityFieldUT protowire.Number = 9001

// urlTestSamplesUT returns the samples the caller asked for, 0 when the
// header is absent or empty.
func urlTestSamplesUT(ctx context.Context) (int, error) {
	requestMetadata, loaded := metadata.FromIncomingContext(ctx)
	if !loaded {
		return 0, nil
	}
	values := requestMetadata.Get(urlTestSamplesHeaderUT)
	if len(values) == 0 {
		return 0, nil
	}
	value := strings.TrimSpace(values[0])
	if value == "" {
		return 0, nil
	}
	samples, err := strconv.Atoi(value)
	if err != nil || samples < 1 || samples > group.MaxQualitySamplesUT {
		return 0, status.Error(codes.InvalidArgument, "invalid URL test samples: "+value)
	}
	return samples, nil
}

type qualityPayloadUT struct {
	Time     int64  `json:"t"` // unix ms
	Samples  int    `json:"n"`
	Failures int    `json:"f"`
	Median   uint16 `json:"m"` // ms
	P90      uint16 `json:"p"` // ms
	Degraded bool   `json:"d,omitempty"`
}

// appendQualityUT adds tag's last quality test, if any, to item.
func appendQualityUT(item *GroupItem, tag string) {
	quality, degraded, loaded := group.LoadQualityUT(tag)
	if !loaded {
		return
	}
	payload, err := json.Marshal(qualityPayloadUT{
		Time:     quality.Time.UnixMilli(),
		Samples:  quality.Samples,
		Failures: quality.Failures,
		Median:   quality.Median,
		P90:      quality.P90,
		Degraded: degraded,
	})
	if err != nil {
		return
	}
	message := item.ProtoReflect()
	unknown := message.GetUnknown()
	unknown = protowire.AppendTag(unknown, qualityFieldUT, protowire.BytesType)
	unknown = protowire.AppendBytes(unknown, payload)
	message.SetUnknown(unknown)
}
