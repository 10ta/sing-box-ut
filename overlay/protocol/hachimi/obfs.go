package hachimi

import (
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/hachimi"
	E "github.com/sagernet/sing/common/exceptions"
)

// mbpsToBytes turns max_mbps into bytes per second.
const mbpsToBytes = 1_000_000 / 8

func obfsOptions(obfs *option.HachimiObfs) (password string, minPacketSize, maxPacketSize int, err error) {
	if obfs == nil {
		return "", 0, 0, nil
	}
	if obfs.Password == "" {
		return "", 0, 0, E.New("missing obfs password")
	}
	switch obfs.Type {
	case hachimi.ObfsTypeGecko:
		return obfs.Password, obfs.MinPacketSize, obfs.MaxPacketSize, nil
	case hachimi.ObfsTypeSalamander:
		return "", 0, 0, E.New("obfs: hachimi offers gecko only (salamander leaves the handshake at a fixed size)")
	default:
		return "", 0, 0, E.New("unknown obfs type: ", obfs.Type)
	}
}
