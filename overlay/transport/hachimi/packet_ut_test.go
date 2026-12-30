package hachimi

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/sagernet/sing/common/buf"
)

// The router sniffs the first datagram of a session with ReadPacket and ends
// the session on any error but a timeout, so an empty datagram must not be one.
// A datagram longer than the buffer must not come out cut.
func TestUDPReadPacketLengths(t *testing.T) {
	const size = 16
	for _, test := range []struct {
		name   string
		length int
		err    error
	}{
		{"empty", 0, nil},
		{"short", 5, nil},
		{"exact", size, nil},
		{"too long", size + 1, io.ErrShortBuffer},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn := newUDPPacketConn(context.Background(), nil, func() {})
			message := allocMessage()
			message.fragmentTotal = 1
			message.destination = "1.2.3.4:53"
			message.data = buf.As(make([]byte, test.length))
			conn.inputPacket(message)
			buffer := buf.NewSize(size)
			defer buffer.Release()
			destination, err := conn.ReadPacket(buffer)
			if !errors.Is(err, test.err) {
				t.Fatalf("error %v, want %v", err, test.err)
			}
			if destination.String() != "1.2.3.4:53" {
				t.Errorf("destination %v", destination)
			}
			if err == nil && buffer.Len() != test.length {
				t.Errorf("%d bytes, want %d", buffer.Len(), test.length)
			}
		})
	}
}
