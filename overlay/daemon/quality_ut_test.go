package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sagernet/sing-box/common/reroute"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

func TestURLTestSamplesUT(t *testing.T) {
	t.Parallel()
	withHeader := func(value string) context.Context {
		return metadata.NewIncomingContext(context.Background(), metadata.Pairs(urlTestSamplesHeaderUT, value))
	}
	for _, testCase := range []struct {
		name    string
		ctx     context.Context
		want    int
		invalid bool
	}{
		{name: "no metadata", ctx: context.Background()},
		{name: "empty", ctx: withHeader(" ")},
		{name: "ten", ctx: withHeader("10"), want: 10},
		{name: "zero", ctx: withHeader("0"), invalid: true},
		{name: "too many", ctx: withHeader("51"), invalid: true},
		{name: "not a number", ctx: withHeader("ten"), invalid: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := urlTestSamplesUT(testCase.ctx)
			if testCase.invalid {
				if status.Code(err) != codes.InvalidArgument {
					t.Fatalf("want InvalidArgument, got %v (%d)", err, got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != testCase.want {
				t.Fatalf("got %d, want %d", got, testCase.want)
			}
		})
	}
}

// The quality field must survive a round trip through the wire format next
// to the known fields, as the dashboard receives it.
func TestQualityPayloadOnTheWireUT(t *testing.T) {
	t.Parallel()
	item := &GroupItem{Tag: "node", Type: "hysteria2", UrlTestDelay: 120}
	payload, err := json.Marshal(qualityPayloadUT{Time: 1, Samples: 10, Failures: 2, Median: 120, P90: 300})
	if err != nil {
		t.Fatal(err)
	}
	unknown := protowire.AppendTag(nil, qualityFieldUT, protowire.BytesType)
	item.ProtoReflect().SetUnknown(protowire.AppendBytes(unknown, payload))

	wire, err := proto.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	var decoded GroupItem
	if err = proto.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Tag != "node" || decoded.UrlTestDelay != 120 {
		t.Fatalf("known fields changed: %+v", &decoded)
	}
	raw := decoded.ProtoReflect().GetUnknown()
	number, wireType, length := protowire.ConsumeTag(raw)
	if length < 0 || number != qualityFieldUT || wireType != protowire.BytesType {
		t.Fatalf("field %d type %d", number, wireType)
	}
	value, n := protowire.ConsumeBytes(raw[length:])
	if n < 0 {
		t.Fatal("truncated payload")
	}
	var got qualityPayloadUT
	if err = json.Unmarshal(value, &got); err != nil {
		t.Fatal(err)
	}
	if got.Samples != 10 || got.Failures != 2 || got.P90 != 300 {
		t.Fatalf("payload %+v", got)
	}
}

// A node with a route check gets field 9002 next to its other fields.
func TestRoutePayloadUT(t *testing.T) {
	t.Parallel()
	reroute.Store("route-node", reroute.Report{
		Time:       time.UnixMilli(5),
		Current:    reroute.Result{Samples: 6, Failures: 1, Median: 300, P90: 340},
		Candidates: []reroute.Result{{Samples: 6, Median: 180, P90: 200}, {Samples: 6, Failures: 6}},
		Chosen:     0,
		Switches:   3,
	})
	item := &GroupItem{Tag: "route-node", Type: "hysteria2"}
	appendQualityUT(item, "route-node")
	raw := item.ProtoReflect().GetUnknown()
	number, wireType, length := protowire.ConsumeTag(raw)
	if length < 0 || number != routeFieldUT || wireType != protowire.BytesType {
		t.Fatalf("field %d type %d", number, wireType)
	}
	value, n := protowire.ConsumeBytes(raw[length:])
	if n < 0 {
		t.Fatal("truncated payload")
	}
	var got routePayloadUT
	if err := json.Unmarshal(value, &got); err != nil {
		t.Fatal(err)
	}
	if got.Time != 5 || got.Chosen != 0 || got.Switches != 3 || got.Current.P90 != 340 || len(got.Candidates) != 2 || got.Candidates[1].Failures != 6 {
		t.Fatalf("payload %+v", got)
	}
}
