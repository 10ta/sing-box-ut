package hachimi

import (
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/hachimi"
	E "github.com/sagernet/sing/common/exceptions"
)

// mbpsToBytes turns max_mbps into bytes per second.
const mbpsToBytes = 1_000_000 / 8

type obfsSettings struct {
	adaptiveMTU                  bool
	fec                          bool
	geckoPassword                string
	minPacketSize, maxPacketSize int
	meowPassword                 string
}

func obfsOptions(obfs *option.HachimiObfs) (obfsSettings, error) {
	if obfs == nil {
		return obfsSettings{}, nil
	}
	if obfs.Password == "" {
		return obfsSettings{}, E.New("missing obfs password")
	}
	switch obfs.Type {
	case hachimi.ObfsTypeGecko:
		if obfs.AdaptiveMTU {
			return obfsSettings{}, E.New("adaptive_mtu requires meow")
		}
		if obfs.FEC {
			return obfsSettings{}, E.New("fec requires meow")
		}
		return obfsSettings{geckoPassword: obfs.Password, minPacketSize: obfs.MinPacketSize, maxPacketSize: obfs.MaxPacketSize}, nil
	case hachimi.ObfsTypeMeow:
		if obfs.MinPacketSize != 0 || obfs.MaxPacketSize != 0 {
			return obfsSettings{}, E.New("meow: min_packet_size and max_packet_size are gecko only")
		}
		if obfs.FEC && obfs.AdaptiveMTU {
			return obfsSettings{}, E.New("meow: fec cannot be combined with adaptive_mtu yet")
		}
		return obfsSettings{meowPassword: obfs.Password, adaptiveMTU: obfs.AdaptiveMTU, fec: obfs.FEC}, nil
	case hachimi.ObfsTypeSalamander:
		return obfsSettings{}, E.New("obfs: hachimi supports gecko and meow, not salamander")
	default:
		return obfsSettings{}, E.New("unknown obfs type: ", obfs.Type)
	}
}
