package hachimi

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"testing"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
)

func sunshinePacket(t *testing.T, c *sunshineCodec, payload []byte) []byte {
	t.Helper()
	var wire []byte
	original := bytes.Clone(payload)
	err := c.Encode(payload, func(b []byte) error {
		if wire != nil || len(b) != 1392 || b[11] != 'V' {
			t.Fatal("expected a single 1392-byte video packet")
		}
		wire = bytes.Clone(b)
		return nil
	})
	if err != nil || wire == nil || !bytes.Equal(payload, original) {
		t.Fatalf("encode failed or changed input: %v", err)
	}
	return wire
}

func TestSunshineVideo(t *testing.T) {
	client := newSunshineCodec(testPassword, false)
	server := newSunshineCodec(testPassword, true)
	for _, pair := range [][2]*sunshineCodec{{client, server}, {server, client}} {
		sender, receiver := pair[0], pair[1]
		var last uint64
		for i, n := range []int{1, 42, 1200, 1358} {
			payload := bytes.Repeat([]byte{0xc0}, n)
			wire := sunshinePacket(t, sender, payload)
			iv := binary.LittleEndian.Uint64(wire)
			if (i != 0 && iv != last+1) || binary.LittleEndian.Uint32(wire[12:]) != uint32(i+1) {
				t.Fatal("IV or frame number out of sequence")
			}
			last = iv
			got, ok := receiver.Decode(wire[:len(wire):len(wire)], nil)
			if !ok || !bytes.Equal(got, payload) {
				t.Fatalf("round trip failed for %d bytes", n)
			}
		}
	}
	for _, n := range []int{0, 1359} {
		if err := client.Encode(make([]byte, n), func([]byte) error { t.Fatal("unexpected write"); return nil }); err == nil {
			t.Fatalf("accepted size %d", n)
		}
	}
	if err := client.Encode([]byte{1}, func([]byte) error { return io.ErrClosedPipe }); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("write error: %v", err)
	}
}

func TestSunshineAuthentication(t *testing.T) {
	client := newSunshineCodec(testPassword, false)
	server := newSunshineCodec(testPassword, true)
	wire := sunshinePacket(t, client, []byte("hello"))
	// Check the video prefix and GCM independently of Decode and its key cache.
	root := hmac.New(sha256.New, []byte(testPassword))
	root.Write([]byte("hachimi/sunshine/v1/client"))
	key := hmac.New(sha256.New, root.Sum(nil))
	key.Write(client.start[:])
	block, err := aes.NewCipher(key.Sum(nil))
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	sealed := append(bytes.Clone(wire[32:]), wire[16:32]...)
	plain, err := gcm.Open(nil, wire[:12], sealed, wire[12:16])
	want := make([]byte, 1360)
	copy(want, "\x05\x00hello")
	if err != nil || !bytes.Equal(plain, want) {
		t.Fatalf("invalid AES-GCM body: %v", err)
	}
	for _, receiver := range []*sunshineCodec{client, newSunshineCodec("wrong", true)} {
		if _, ok := receiver.Decode(bytes.Clone(wire), nil); ok {
			t.Fatal("accepted reflection or wrong password")
		}
	}
	for _, pos := range []int{0, 10, 11, 12, 15, 16, 31, 32, 1391} {
		bad := bytes.Clone(wire)
		bad[pos] ^= 1
		if _, ok := server.Decode(bad, nil); ok {
			t.Fatalf("accepted tampering at %d", pos)
		}
	}
	for _, bad := range [][]byte{nil, wire[:1391], append(bytes.Clone(wire), 0)} {
		if _, ok := server.Decode(bad, nil); ok {
			t.Fatal("accepted wrong wire size")
		}
	}
}

func TestSunshineReordering(t *testing.T) {
	client := newSunshineCodec(testPassword, false)
	server := newSunshineCodec(testPassword, true)
	for _, boundary := range []uint64{1 << 24, 1 << 32} {
		client.counter.Store(boundary - 2)
		before := sunshinePacket(t, client, []byte{1})
		after := sunshinePacket(t, client, []byte{2})
		for i, wire := range [][]byte{after, before} {
			if got, ok := server.Decode(wire, nil); !ok || !bytes.Equal(got, []byte{byte(2 - i)}) {
				t.Fatalf("lost packet across boundary %d", boundary)
			}
		}
	}
}

func TestSunshineConcurrent(t *testing.T) {
	sender := newSunshineCodec(testPassword, true)
	var seen sync.Map
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 128 {
				err := sender.Encode([]byte{1}, func(wire []byte) error {
					if _, loaded := seen.LoadOrStore([12]byte(wire), true); loaded {
						t.Error("repeated IV")
					}
					return nil
				})
				if err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
}

func TestSunshinePacketBudget(t *testing.T) {
	for initial, want := range map[uint16]uint16{0: 1358, 1200: 1200, 1452: 1358} {
		config := &quic.Config{InitialPacketSize: initial}
		var cc congestion.Options
		configureSunshine(config, &cc)
		if !config.DisablePathMTUDiscovery || config.InitialPacketSize != want || cc.FixedDatagramSize != 1392 {
			t.Fatalf("invalid packet budget for %d", initial)
		}
	}
}
