package hachimi

import (
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/hachimi"
	E "github.com/sagernet/sing/common/exceptions"
)

// mbpsToBytes turns max_mbps into bytes per second.
const mbpsToBytes = 1_000_000 / 8

type obfsSettings struct {
	adaptiveMTU  bool
	fec          bool
	meowPassword string
}

func obfsOptions(obfs *option.HachimiObfs) (obfsSettings, error) {
	if obfs == nil {
		return obfsSettings{}, nil
	}
	if obfs.Password == "" {
		return obfsSettings{}, E.New("missing obfs password")
	}
	switch obfs.Type {
	case hachimi.ObfsTypeMeow:
		if obfs.FEC && obfs.AdaptiveMTU {
			return obfsSettings{}, E.New("meow: fec cannot be combined with adaptive_mtu yet")
		}
		return obfsSettings{meowPassword: obfs.Password, adaptiveMTU: obfs.AdaptiveMTU, fec: obfs.FEC}, nil
	default:
		return obfsSettings{}, E.New("obfs: hachimi supports meow only, not ", obfs.Type)
	}
}
