package option

import "github.com/sagernet/sing/common/json/badoption"

// HachimiObfs is gecko only: salamander without the split, padded handshake
// leaves the first packets at a fixed size, so hachimi does not offer it.
type HachimiObfs struct {
	Type          string `json:"type,omitempty" enum:"gecko"`
	Password      string `json:"password,omitempty"`
	MinPacketSize int    `json:"min_packet_size,omitempty"`
	MaxPacketSize int    `json:"max_packet_size,omitempty"`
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
	MaxMbps int `json:"max_mbps,omitempty"`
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
	MaxMbps             int  `json:"max_mbps,omitempty"`
	DisableChromeParrot bool `json:"disable_chrome_parrot,omitempty"`
}
