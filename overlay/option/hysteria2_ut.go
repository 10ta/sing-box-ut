package option

import "github.com/sagernet/sing/common/json/badoption"

// UTRerouteOptions has a hysteria2 outbound check its route against fresh
// ones and move new connections to a clearly better one
// (protocol/hysteria2/reroute_ut.go).
type UTRerouteOptions struct {
	Candidates int                `json:"candidates,omitempty"`
	Samples    int                `json:"samples,omitempty"`
	Interval   badoption.Duration `json:"interval,omitempty"`
	Margin     uint16             `json:"margin,omitempty"`
	URL        string             `json:"url,omitempty"`
	Probes     int                `json:"probes,omitempty"`
	Probe      string             `json:"probe,omitempty"`
}
