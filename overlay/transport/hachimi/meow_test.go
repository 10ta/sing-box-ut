package hachimi

import (
	"bytes"
	"encoding/hex"
	"io"
	"sync"
	"testing"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
)

func meowPacket(t *testing.T, c *meowCodec, data []byte) []byte {
	t.Helper()
	orig := bytes.Clone(data)
	var wire []byte
	err := c.Encode(data, func(b []byte) error {
		if wire != nil || len(b) != len(data)+36 {
			t.Fatal("wrong packet count or length")
		}
		wire = bytes.Clone(b)
		return nil
	})
	if err != nil || wire == nil || !bytes.Equal(orig, data) {
		t.Fatalf("encode failed or modified input: %v", err)
	}
	return wire
}

func TestMeowDatagrams(t *testing.T) {
	client, server := newMeowCodec(testPassword, false), newMeowCodec(testPassword, true)
	for _, pair := range [][2]*meowCodec{{client, server}, {server, client}} {
		for _, n := range []int{1, 42, 1200, 1355, 1356} {
			payload := bytes.Repeat([]byte{0xab}, n)
			wire := meowPacket(t, pair[0], payload)
			if got, ok := pair[1].Decode(wire[:len(wire):len(wire)], nil); !ok || !bytes.Equal(got, payload) {
				t.Fatalf("round trip: %d", n)
			}
		}
	}
	for _, size := range []int{0, 1357} {
		if err := client.Encode(make([]byte, size), func([]byte) error { t.Fatal("unexpected write"); return nil }); err == nil {
			t.Fatalf("accepted %d bytes", size)
		}
	}
	var failed [meowHeader]byte
	if err := client.Encode([]byte{1}, func(b []byte) error { failed = [meowHeader]byte(b); return io.ErrClosedPipe }); err != io.ErrClosedPipe {
		t.Fatal(err)
	}
	if [meowHeader]byte(meowPacket(t, client, []byte{1})) == failed {
		t.Fatal("reused a failed write's nonce")
	}
}

func TestMeowVector(t *testing.T) {
	// Independently generated with Python cryptography HKDF and AESGCM.
	const secret = "meow-test-secret-for-fixture"
	wire, err := hex.DecodeString("000102030405060708090a0b0c0d0e0f000102036b6eb227ff8e707e3d59b0b263cb45f8eb83b2cf388553")
	if err != nil {
		t.Fatal(err)
	}
	client, server := newMeowCodec(secret, false), newMeowCodec(secret, true)
	client.send, err = client.key([16]byte(wire), client.tx)
	if err != nil {
		t.Fatal(err)
	}
	client.next = 0x010203
	if got := meowPacket(t, client, []byte("hachimi")); !bytes.Equal(got, wire) {
		t.Fatalf("wrong encoding %x", got)
	}
	for _, recv := range []*meowCodec{client, newMeowCodec("wrong", true)} {
		if _, ok := recv.Decode(bytes.Clone(wire), nil); ok {
			t.Fatal("accepted wrong direction or password")
		}
	}
	for i := range wire {
		bad := bytes.Clone(wire)
		bad[i] ^= 1
		if _, ok := server.Decode(bad, nil); ok {
			t.Fatalf("accepted modified byte %d", i)
		}
	}
	for n := 0; n < len(wire); n++ {
		if _, ok := server.Decode(bytes.Clone(wire[:n]), nil); ok {
			t.Fatalf("accepted truncation %d", n)
		}
	}
	for _, bad := range [][]byte{append(bytes.Clone(wire), 0), make([]byte, 1393)} {
		if _, ok := server.Decode(bad, nil); ok {
			t.Fatal("accepted extended datagram")
		}
	}
	for i := range server.recv {
		if server.recv[i].Load() != nil {
			t.Fatal("cached unauthenticated key")
		}
	}
	if got, ok := server.Decode(wire, nil); !ok || string(got) != "hachimi" {
		t.Fatal("failed to open test vector")
	}
}

func TestMeowRotation(t *testing.T) {
	c, s := newMeowCodec(testPassword, false), newMeowCodec(testPassword, true)
	meowPacket(t, c, []byte{1})
	c.next = meowKeyPackets - 1
	before := meowPacket(t, c, []byte{2})
	after := meowPacket(t, c, []byte{3})
	if bytes.Equal(before[:16], after[:16]) || c.next != 1 {
		t.Fatal("key did not rotate")
	}
	for i, b := range [][]byte{after, before} {
		if got, ok := s.Decode(b, nil); !ok || !bytes.Equal(got, []byte{byte(3 - i)}) {
			t.Fatal("reordered packet failed")
		}
	}
}

func TestMeowConcurrent(t *testing.T) {
	sender, receiver := newMeowCodec(testPassword, true), newMeowCodec(testPassword, false)
	var seen sync.Map
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 128 {
				err := sender.Encode([]byte{1}, func(b []byte) error {
					if _, loaded := seen.LoadOrStore([meowHeader]byte(b), true); loaded {
						t.Error("repeated salt/sequence")
					}
					if got, ok := receiver.Decode(bytes.Clone(b), nil); !ok || !bytes.Equal(got, []byte{1}) {
						t.Error("concurrent decode")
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

func TestMeowPacketBudget(t *testing.T) {
	for initial, want := range map[uint16]uint16{0: 1356, 1200: 1200, 1452: 1356} {
		config := &quic.Config{InitialPacketSize: initial}
		var cc congestion.Options
		configureMeow(config, &cc, false)
		if !config.DisablePathMTUDiscovery || config.InitialPacketSize != want || cc.DatagramOverhead != 36 {
			t.Fatalf("budget for %d", initial)
		}
	}
}

func TestMeowSharedListener(t *testing.T) {
	// Two independent clients with salts mapped to the same cache slot.
	listener := newMeowCodec(testPassword, true)
	var peers [2]*meowCodec
	for i := range peers {
		peer := newMeowCodec(testPassword, false)
		key, err := peer.key([16]byte{42, byte(i)}, peer.tx)
		if err != nil {
			t.Fatal(err)
		}
		peer.send = key
		peers[i] = peer
	}
	for round := range 4 {
		for i, peer := range peers {
			data := []byte{byte(round), byte(i)}
			wire := meowPacket(t, peer, data)
			got, ok := listener.Decode(wire, nil)
			if !ok || !bytes.Equal(got, data) {
				t.Fatalf("peer %d round %d", i, round)
			}
		}
	}
}
