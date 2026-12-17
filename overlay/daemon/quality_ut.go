package daemon

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/sagernet/sing-box/common/reroute"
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

// routeFieldUT carries the last route check of a node with ut_reroute
// (common/reroute), the same way.
const routeFieldUT protowire.Number = 9002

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

// appendQualityUT adds tag's last quality test and route check, if any, to
// item.
func appendQualityUT(item *GroupItem, tag string) {
	if quality, degraded, loaded := group.LoadQualityUT(tag); loaded {
		appendFieldUT(item, qualityFieldUT, qualityPayloadUT{
			Time:     quality.Time.UnixMilli(),
			Samples:  quality.Samples,
			Failures: quality.Failures,
			Median:   quality.Median,
			P90:      quality.P90,
			Degraded: degraded,
		})
	}
	if report, loaded := reroute.Load(tag); loaded {
		payload := routePayloadUT{
			Time:       report.Time.UnixMilli(),
			Current:    routeResultPayloadOfUT(report.Current),
			Candidates: make([]routeResultPayloadUT, 0, len(report.Candidates)),
			Chosen:     report.Chosen,
			Switches:   report.Switches,
		}
		for _, candidate := range report.Candidates {
			payload.Candidates = append(payload.Candidates, routeResultPayloadOfUT(candidate))
		}
		appendFieldUT(item, routeFieldUT, payload)
	}
}

type routeResultPayloadUT struct {
	Samples  int    `json:"n"`
	Failures int    `json:"f"`
	Median   uint16 `json:"m"` // ms
	P90      uint16 `json:"p"` // ms
}

func routeResultPayloadOfUT(result reroute.Result) routeResultPayloadUT {
	return routeResultPayloadUT{
		Samples:  result.Samples,
		Failures: result.Failures,
		Median:   result.Median,
		P90:      result.P90,
	}
}

type routePayloadUT struct {
	Time       int64                  `json:"t"` // unix ms
	Current    routeResultPayloadUT   `json:"c"`
	Candidates []routeResultPayloadUT `json:"a"`
	Chosen     int                    `json:"x"` // index into a; -1: the route in use was kept
	Switches   int                    `json:"k"`
}

func appendFieldUT(item *GroupItem, field protowire.Number, value any) {
	payload, err := json.Marshal(value)
	if err != nil {
		return
	}
	message := item.ProtoReflect()
	unknown := message.GetUnknown()
	unknown = protowire.AppendTag(unknown, field, protowire.BytesType)
	unknown = protowire.AppendBytes(unknown, payload)
	message.SetUnknown(unknown)
}
