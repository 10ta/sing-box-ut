package option

import "github.com/sagernet/sing/common/json/badoption"

type HachimiObfs struct {
	Type        string `json:"type,omitempty" enum:"meow"`
	Password    string `json:"password,omitempty"`
	AdaptiveMTU bool   `json:"adaptive_mtu,omitempty"`
	FEC         bool   `json:"fec,omitempty"` // experimental, both ends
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
	HachimiTrace           bool                           `json:"hachimi_trace,omitempty"`
	QueueTarget            badoption.Duration             `json:"queue_target,omitempty"`
	ExperimentalCongestion *HachimiExperimentalCongestion `json:"experimental_congestion,omitempty"`
	// AcceptLogReport logs what clients with log_report send.
	AcceptLogReport bool `json:"accept_log_report,omitempty"`
	// LogReportListen is a loopback address and port where they send it by
	// their http_client.
	LogReportListen string `json:"log_report_listen,omitempty"`
	// EvidenceFile takes records of the connections, with HachimiTrace: those
	// of this inbound and those of clients with log_report.evidence. Inbounds
	// of one process may share it; the two of a download have to.
	EvidenceFile string `json:"evidence_file,omitempty"`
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
	HachimiTrace           bool                           `json:"hachimi_trace,omitempty"`
	QueueTarget            badoption.Duration             `json:"queue_target,omitempty"`
	ExperimentalCongestion *HachimiExperimentalCongestion `json:"experimental_congestion,omitempty"`
	DisableChromeParrot    bool                           `json:"disable_chrome_parrot,omitempty"`
	// HandshakePorts is how many source ports a new connection shakes hands
	// from at once, 1 to 4; the first to complete is used. Default 2, or 1
	// where the handshakes are in plain sight as those of Chrome.
	HandshakePorts int                     `json:"handshake_ports,omitempty"`
	PathSelection  *HachimiPathSelection   `json:"path_selection,omitempty"`
	Download       *HachimiDownloadOptions `json:"download,omitempty"`
	LogReport      *HachimiLogReport       `json:"log_report,omitempty"`
}

// HachimiLogReport sends log lines through the tunnel to the server, which logs
// them if it has accept_log_report. Without All these are the lines about this
// outbound, its dialer and the network; with it all of the process, and so the
// destinations of every other outbound too. While the outbound does not work
// they go to URL by HTTPClient, whose detour is another outbound to the same
// server; URL leads to its log_report_listen.
//
// With Evidence it sends records instead, with HachimiTrace, and no line of the
// log: what happened to the connections, without addresses, destinations or
// Name. The server needs evidence_file for it.
type HachimiLogReport struct {
	Name       string             `json:"name"` // names this device in the server's log
	Evidence   bool               `json:"evidence,omitempty"`
	All        bool               `json:"all,omitempty"`
	HTTPClient *HTTPClientOptions `json:"http_client,omitempty"`
	URL        string             `json:"url,omitempty"`
}

// HachimiDownloadOptions gives the download a connection of its own, as the
// download object of the XHTTP transport does; the outbound's own server and
// dial options are then those of the upload. Everything not set here is the
// same for both. The server needs one process for both ports.
type HachimiDownloadOptions struct {
	Server     string `json:"server,omitempty"` // default: that of the upload
	ServerPort uint16 `json:"server_port,omitempty"`
	Mambo      bool   `json:"mambo,omitempty"` // not taken over from the upload

	// Optional replacements, not merges. Omission preserves the shared defaults.
	TLS                    *OutboundTLSOptions            `json:"tls,omitempty"`
	Obfs                   *HachimiObfs                   `json:"obfs,omitempty"`
	PathSelection          *HachimiPathSelection          `json:"path_selection,omitempty"`
	HandshakePorts         *int                           `json:"handshake_ports,omitempty"`
	MaxMbps                *int                           `json:"max_mbps,omitempty"`
	QueueTarget            *badoption.Duration            `json:"queue_target,omitempty"`
	ExperimentalCongestion *HachimiExperimentalCongestion `json:"experimental_congestion,omitempty"`
	Dialer                 *DialerOptions                 `json:"dialer,omitempty"`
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
