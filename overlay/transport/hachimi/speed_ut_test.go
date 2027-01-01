package hachimi

import (
	"net"
	"testing"
)

func TestPlaceOf(t *testing.T) {
	place := func(address string) any {
		addr, err := net.ResolveUDPAddr("udp", address)
		if err != nil {
			t.Fatal(err)
		}
		return speedPlace[int]{1, placeOf(addr)}
	}
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"192.0.2.1:1000", "192.0.2.1:2000", true},
		{"192.0.2.1:1000", "192.0.2.2:1000", false},
		{"[2001:db8::1]:1000", "[2001:db8::2]:2000", true},
		{"[2001:db8::1]:1000", "[2001:db8:0:1::1]:1000", false},
	} {
		if same := place(c.a) == place(c.b); same != c.same {
			t.Errorf("%s and %s the same place: %v", c.a, c.b, same)
		}
	}
}
