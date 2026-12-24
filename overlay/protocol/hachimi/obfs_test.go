package hachimi

import (
	"testing"

	"github.com/sagernet/sing-box/option"
)

func TestObfsOptions(t *testing.T) {
	if got, err := obfsOptions(nil); err != nil || got != (obfsSettings{}) {
		t.Fatalf("plain: %+v, %v", got, err)
	}
	if got, err := obfsOptions(&option.HachimiObfs{Type: "meow", Password: "key"}); err != nil || got != (obfsSettings{meowPassword: "key"}) {
		t.Fatalf("meow: %+v, %v", got, err)
	}
	if got, err := obfsOptions(&option.HachimiObfs{Type: "meow", Password: "key", AdaptiveMTU: true}); err != nil || !got.adaptiveMTU {
		t.Fatalf("adaptive: %+v, %v", got, err)
	}
	for _, bad := range []option.HachimiObfs{
		{Type: "gecko", Password: "key"},
		{Type: "meow"},
		{Type: "salamander", Password: "key"},
		{Type: "unknown", Password: "key"},
	} {
		if _, err := obfsOptions(&bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}
