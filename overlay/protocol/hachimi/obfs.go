package hachimi

import (
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/hachimi"
	E "github.com/sagernet/sing/common/exceptions"
)

// mbpsToBytes turns max_mbps into bytes per second.
const mbpsToBytes = 1_000_000 / 8

type obfsSettings struct {
	geckoPassword                string
	minPacketSize, maxPacketSize int
	sunshinePassword             string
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
		return obfsSettings{geckoPassword: obfs.Password, minPacketSize: obfs.MinPacketSize, maxPacketSize: obfs.MaxPacketSize}, nil
	case hachimi.ObfsTypeSunshine:
		if obfs.MinPacketSize != 0 || obfs.MaxPacketSize != 0 {
			return obfsSettings{}, E.New("sunshine: fixed 1392-byte packets; min_packet_size and max_packet_size are gecko only")
		}
		return obfsSettings{sunshinePassword: obfs.Password}, nil
	case hachimi.ObfsTypeSalamander:
		return obfsSettings{}, E.New("obfs: hachimi supports gecko and sunshine, not salamander")
	default:
		return obfsSettings{}, E.New("unknown obfs type: ", obfs.Type)
	}
}
