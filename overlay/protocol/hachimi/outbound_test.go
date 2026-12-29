package hachimi

import (
	"testing"

	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/hachimi"
)

func TestHandshakePorts(t *testing.T) {
	meow := &option.HachimiObfs{Type: "meow"}
	for _, test := range []struct {
		name    string
		options option.HachimiOutboundOptions
		want    int
	}{
		{"meow", option.HachimiOutboundOptions{Obfs: meow}, hachimi.DefaultHandshakePorts},
		{"mambo", option.HachimiOutboundOptions{Obfs: meow, DialerOptions: option.DialerOptions{Mambo: true}}, hachimi.DefaultHandshakePorts},
		{"plain", option.HachimiOutboundOptions{DisableChromeParrot: true}, hachimi.DefaultHandshakePorts},
		{"plain as Chrome", option.HachimiOutboundOptions{}, 1},
		{"plain as Chrome, set", option.HachimiOutboundOptions{HandshakePorts: 2}, 2},
		{"off", option.HachimiOutboundOptions{Obfs: meow, HandshakePorts: 1}, 1},
	} {
		if got := handshakePorts(test.options); got != test.want {
			t.Errorf("%s: %d, want %d", test.name, got, test.want)
		}
	}
}
