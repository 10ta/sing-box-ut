package option

import "github.com/sagernet/sing/common/json/badoption"

// MinPacketSize and MaxPacketSize apply to gecko only. AdaptiveMTU is meow only.
type HachimiObfs struct {
	Type          string `json:"type,omitempty" enum:"gecko,meow"`
	Password      string `json:"password,omitempty"`
	MinPacketSize int    `json:"min_packet_size,omitempty"`
	MaxPacketSize int    `json:"max_packet_size,omitempty"`
	AdaptiveMTU   bool   `json:"adaptive_mtu,omitempty"`
	FEC           bool   `json:"fec,omitempty"` // experimental, meow only, both ends
}

type HachimiInboundOptions struct {
	ListenOptions
	Obfs  *HachimiObfs    `json:"obfs,omitempty"`
	Users []Hysteria2User `json:"users,omitempty"`
	InboundTLSOptionsContainer
	QUICOptions
	Masquerade *Hysteria2Masquerade `json:"masquerade,omitempty"`
	// MaxMbps caps what the server sends, all connections together, in
	// Mbit/s on the wire; 0 = no cap.
	MaxMbps                int                            `json:"max_mbps,omitempty"`
	HachimiTrace           *bool                          `json:"hachimi_trace,omitempty"`
	QueueTarget            badoption.Duration             `json:"queue_target,omitempty"`
	ExperimentalCongestion *HachimiExperimentalCongestion `json:"experimental_congestion,omitempty"`
}

type HachimiOutboundOptions struct {
	DialerOptions
	ServerOptions
	ServerPorts    LegacyListable[string] `json:"server_ports,omitempty"`
	HopInterval    badoption.Duration     `json:"hop_interval,omitempty"`
	HopIntervalMax badoption.Duration     `json:"hop_interval_max,omitempty"`
	Obfs           *HachimiObfs           `json:"obfs,omitempty"`
	Password       string                 `json:"password,omitempty"`
	Network        NetworkList            `json:"network,omitempty"`
	OutboundTLSOptionsContainer
	QUICOptions
	// MaxMbps caps what the client sends (upload), in Mbit/s on the wire;
	// 0 = no cap.
	MaxMbps                int                            `json:"max_mbps,omitempty"`
	HachimiTrace           *bool                          `json:"hachimi_trace,omitempty"`
	QueueTarget            badoption.Duration             `json:"queue_target,omitempty"`
	ExperimentalCongestion *HachimiExperimentalCongestion `json:"experimental_congestion,omitempty"`
	DisableChromeParrot    bool                           `json:"disable_chrome_parrot,omitempty"`
	PathSelection          *HachimiPathSelection          `json:"path_selection,omitempty"`
}

// HachimiPathSelection keeps candidate sockets (new source ports) open,
// measures them with QUIC path probes and moves the connection to a clearly
// faster one. Client only; any hachimi or Hysteria 2 server follows.
type HachimiPathSelection struct {
	Enabled       bool               `json:"enabled,omitempty"`
	Candidates    int                `json:"candidates,omitempty"`
	ProbeInterval badoption.Duration `json:"probe_interval,omitempty"`
	Margin        badoption.Duration `json:"margin,omitempty"`
}

// HachimiExperimentalCongestion overrides the controller's constants for
// field experiments; unset fields keep the defaults. Not a stable interface:
// fields may change or go away once the defaults are settled.
type HachimiExperimentalCongestion struct {
	StreamStartup           bool               `json:"stream_startup,omitempty"`
	BrakeQueueShare         float64            `json:"brake_queue_share,omitempty"`
	BrakeQueueMin           badoption.Duration `json:"brake_queue_min,omitempty"`
	BrakeMaxBackoff         int                `json:"brake_max_backoff,omitempty"`
	CwndGain                float64            `json:"cwnd_gain,omitempty"`
	AckHeightMaxBDP         float64            `json:"ack_height_max_bdp,omitempty"`
	LossMaxRate             float64            `json:"loss_max_rate,omitempty"`
	KneeMinExtraLoss        float64            `json:"knee_min_extra_loss,omitempty"`
	KneeMaxBackoff          int                `json:"knee_max_backoff,omitempty"`
	DisableBrake            bool               `json:"disable_brake,omitempty"`
	DisableLossCompensation bool               `json:"disable_loss_compensation,omitempty"`
	DisableKnee             bool               `json:"disable_knee,omitempty"`
}
