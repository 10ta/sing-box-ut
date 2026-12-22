package option

import (
	"encoding/json"
	"testing"
)

func TestHachimiTraceOption(t *testing.T) {
	for _, input := range []string{`{}`, `{"hachimi_trace":true}`, `{"hachimi_trace":false}`, `{"hachimi_trace":1}`} {
		var in HachimiInboundOptions
		var out HachimiOutboundOptions
		for _, tc := range []struct {
			options any
			trace   **bool
		}{{&in, &in.HachimiTrace}, {&out, &out.HachimiTrace}} {
			err := json.Unmarshal([]byte(input), tc.options)
			if input == `{"hachimi_trace":1}` {
				if err == nil {
					t.Fatalf("%T accepted a number", tc.options)
				}
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			got := *tc.trace
			if (got == nil) != (input == `{}`) || (got != nil && *got != (input == `{"hachimi_trace":true}`)) {
				t.Fatalf("%T: wrong trace value for %s", tc.options, input)
			}
		}
	}
}
