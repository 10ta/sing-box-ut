package hachimi

import (
	"testing"

	"github.com/sagernet/sing-box/option"
)

func TestObfsOptions(t *testing.T) {
	if got, err := obfsOptions(nil); err != nil || got != (obfsSettings{}) {
		t.Fatalf("plain: %+v, %v", got, err)
	}
	if got, err := obfsOptions(&option.HachimiObfs{Type: "sunshine", Password: "key"}); err != nil || got != (obfsSettings{sunshinePassword: "key"}) {
		t.Fatalf("sunshine: %+v, %v", got, err)
	}
	if got, err := obfsOptions(&option.HachimiObfs{Type: "gecko", Password: "key", MinPacketSize: 500, MaxPacketSize: 900}); err != nil || got != (obfsSettings{geckoPassword: "key", minPacketSize: 500, maxPacketSize: 900}) {
		t.Fatalf("gecko: %+v, %v", got, err)
	}
	for _, bad := range []option.HachimiObfs{
		{Type: "sunshine"},
		{Type: "sunshine", Password: "key", MinPacketSize: 512},
		{Type: "sunshine", Password: "key", MaxPacketSize: 1392},
		{Type: "salamander", Password: "key"},
		{Type: "unknown", Password: "key"},
	} {
		if _, err := obfsOptions(&bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}
