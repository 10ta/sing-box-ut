package option

import "github.com/sagernet/sing/common/json/badoption"

// UTQualityOptions turns a group's checks into quality tests: several requests
// per member instead of one, scored by their 90th percentile delay and how
// many failed (protocol/group/quality_ut.go).
type UTQualityOptions struct {
	Samples     int    `json:"samples,omitempty"`
	LossPenalty uint16 `json:"loss_penalty,omitempty"`
	DegradeLoss uint8  `json:"degrade_loss,omitempty"`
}

// UTBalanceOutboundOptions is the ut_balance group: connections spread over
// the members that pass their quality test, one member per site.
type UTBalanceOutboundOptions struct {
	Outbounds   []string           `json:"outbounds" reference:"outbound"`
	URL         string             `json:"url,omitempty"`
	Interval    badoption.Duration `json:"interval,omitempty"`
	IdleTimeout badoption.Duration `json:"idle_timeout,omitempty"`
	UTQuality   *UTQualityOptions  `json:"ut_quality,omitempty"`
}
