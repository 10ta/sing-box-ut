package protocol

import (
	"bytes"
	"testing"

	"github.com/sagernet/quic-go/quicvarint"
	"github.com/sagernet/sing/common/buf"
)

// Buffers come from a pool: the padding must not carry what one held before.
func TestTCPResponsePaddingIsBlank(t *testing.T) {
	payload := []byte("payload")
	for range 200 {
		used := buf.NewSize(1024)
		used.Extend(used.FreeLen())
		for i := range used.Bytes() {
			used.Bytes()[i] = 0xAA
		}
		used.Release()

		response := WriteTCPResponse(true, "", payload)
		reader := bytes.NewReader(response.Bytes()[2:]) // status, empty message
		paddingLen, err := quicvarint.Read(reader)
		if err != nil {
			t.Fatal(err)
		}
		rest := response.Bytes()[response.Len()-reader.Len():]
		if len(rest) != int(paddingLen)+len(payload) || !bytes.HasSuffix(rest, payload) {
			t.Fatalf("%d bytes after the padding length %d", len(rest), paddingLen)
		}
		if i := bytes.IndexFunc(rest[:paddingLen], func(r rune) bool { return r != 0 }); i >= 0 {
			t.Fatalf("padding byte %d is %#x", i, rest[i])
		}
		response.Release()
	}
}
