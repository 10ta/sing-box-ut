package mimic

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/netip"
	"os"
	"testing"

	"github.com/10ta/sing-box-ut/tools/manbo/internal/mimic/mimictest"
)

var (
	local4  = netip.MustParseAddrPort("192.0.2.10:40000")
	remote4 = netip.MustParseAddrPort("198.51.100.20:27029")
	local6  = netip.MustParseAddrPort("[2001:db8::10]:40001")
	remote6 = netip.MustParseAddrPort("[2001:db8:1::20]:27030")
)

func newFlow(t testing.TB, local, remote netip.AddrPort) *Flow {
	t.Helper()
	flow, err := NewFlow(local, remote)
	if err != nil {
		t.Fatal(err)
	}
	return flow
}

func payload(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i>>8 + 1)
	}
	return b
}

func encode(flow *Flow, datagram []byte, h Header) []byte {
	frame := make([]byte, FrameOverhead+len(datagram))
	copy(frame[DatagramOffset:], datagram)
	return flow.Encode(frame, len(datagram), h)[Headroom:]
}

// Both sides of 12 bytes, where the layout changes, odd and even lengths, a
// QUIC Initial and the largest Meow packet, against the byte-by-byte model.
func TestDataSegments(t *testing.T) {
	sizes := []int{0, 1, 2, 3, 7, 11, 12, 13, 14, 23, 24, 25, 100, 101, 1200, 1250, 1391, 1392, 1460}
	for _, flow := range []*Flow{newFlow(t, local4, remote4), newFlow(t, local6, remote6)} {
		back := newFlow(t, flow.Remote, flow.Local)
		for _, n := range sizes {
			datagram := payload(n)
			h := Header{Seq: 0xfffffff0 + uint32(n), Ack: 0x01020304, Window: 0x3400}
			got := encode(flow, datagram, h)
			flags := byte(0x10)
			if n < 2 {
				flags = 0x18
			}
			want := mimictest.Wire{
				Src: flow.Local, Dst: flow.Remote, Seq: h.Seq, Ack: h.Ack, Flags: flags, Window: h.Window,
				Payload: mimictest.Mangle(datagram),
			}.Bytes()
			if !bytes.Equal(got, want) {
				t.Fatalf("%v, %d bytes:\n got %x\nwant %x", flow.Remote, n, got, want)
			}
			if len(got) != 20+n {
				t.Fatalf("%d bytes became %d: a segment is 12 longer than the UDP packet", n, len(got))
			}
			if !back.Verify(got) {
				t.Fatalf("%d bytes: the checksum does not verify", n)
			}
			segment, err := Parse(got)
			if err != nil {
				t.Fatal(err)
			}
			if restored := segment.Datagram(); !bytes.Equal(restored, datagram) {
				t.Fatalf("%d bytes came back as %x", n, restored)
			}
		}
	}
}

// The layout spelled out once by hand.
func TestLayout(t *testing.T) {
	got := encode(newFlow(t, local4, remote4), []byte("abcdefghijklMNO"), Header{Seq: 1, Ack: 2, Window: 3})
	if string(got[20:]) != "MNOabcdefghijkl" {
		t.Fatalf("payload %q", got[20:])
	}
	if want := "9c4069950000000100000002" + "50100003"; hex.EncodeToString(got[:16]) != want {
		t.Fatalf("header %x, want %s", got[:16], want)
	}
}

func TestControlSegments(t *testing.T) {
	flow := newFlow(t, local4, remote4)
	for _, test := range []struct {
		name    string
		control Control
		options []byte
		payload []byte
	}{
		{"SYN", Control{Header: Header{Seq: 9, Flags: SYN, Window: 0xffff}, MSS: 1460}, []byte{2, 4, 0x05, 0xb4, 1, 3, 3, 12, 1, 1, 4, 2}, nil},
		{"ACK", Control{Header: Header{Seq: 9, Ack: 5, Flags: ACK, Window: 7}}, nil, nil},
		{"probe", Control{Header: Header{Seq: 9, Ack: 5, Flags: ACK, Window: 7}, Probe: true}, nil, []byte{0}},
		{"RST", Control{Header: Header{Seq: 9, Flags: RST}}, nil, nil},
	} {
		// a used buffer must not show through
		frame := bytes.Repeat([]byte{0xaa}, FrameOverhead+16)
		got := flow.EncodeControl(frame[:0], test.control)[Headroom:]
		want := mimictest.Wire{
			Src: local4, Dst: remote4, Seq: test.control.Seq, Ack: test.control.Ack, Flags: test.control.Flags,
			Window: test.control.Window, Options: test.options, Payload: test.payload,
		}.Bytes()
		if !bytes.Equal(got, want) {
			t.Errorf("%s:\n got %x\nwant %x", test.name, got, want)
		}
	}
}

// The kernel hands over several segments as one; each is a datagram.
func TestCut(t *testing.T) {
	flow := newFlow(t, remote4, local4)
	for _, sizes := range [][]int{{1392, 1392, 1392, 40}, {100, 100}, {50, 1}, {1392}, {13, 13, 13, 13}, {5, 5, 2}} {
		var merged []byte
		var want [][]byte
		seq := uint32(0xffffff00)
		for i, n := range sizes {
			datagram := payload(n + i)[i:]
			segment := encode(flow, datagram, Header{Seq: seq, Ack: 1, Window: 2})
			seq += uint32(n)
			want = append(want, datagram)
			if i == 0 {
				merged = append(merged, segment...)
			} else {
				merged = append(merged, segment[20:]...)
				merged[13] |= segment[13] & PSH
			}
		}
		segment, err := Parse(merged)
		if err != nil {
			t.Fatal(err)
		}
		seq = 0xffffff00
		for i, more := 0, true; more; i++ {
			var part Segment
			part, more = segment.Cut(sizes[0])
			if part.Seq != seq || more != (i < len(sizes)-1) {
				t.Fatalf("%v: part %d has sequence number %d, want %d; more %v", sizes, i, part.Seq, seq, more)
			}
			if push := part.Flags&PSH != 0; push != (sizes[i] < 2) {
				t.Fatalf("%v: part %d: PSH %v", sizes, i, push)
			}
			seq += uint32(sizes[i])
			if got := part.Datagram(); !bytes.Equal(got, want[i]) {
				t.Fatalf("%v: part %d is %x, want %x", sizes, i, got, want[i])
			}
		}
	}
}

func TestParseRejects(t *testing.T) {
	good := encode(newFlow(t, local4, remote4), payload(30), Header{})
	at := func(i int, v byte) []byte {
		b := bytes.Clone(good)
		b[i] = v
		return b
	}
	for name, test := range map[string]struct {
		segment []byte
		want    error
	}{
		"empty":               {nil, ErrTruncated},
		"short":               {good[:19], ErrTruncated},
		"small data offset":   {at(12, 0x40), ErrMalformed},
		"large data offset":   {at(12, 0xf0), ErrTruncated},
		"option of length 0":  {append(append(bytes.Clone(good[:12]), 0x60, SYN), append(bytes.Clone(good[14:20]), 8, 0, 0, 0)...), ErrMalformed},
		"option past the end": {append(append(bytes.Clone(good[:12]), 0x60, SYN), append(bytes.Clone(good[14:20]), 8, 10, 0, 0)...), ErrMalformed},
		"window scale 15":     {append(append(bytes.Clone(good[:12]), 0x60, SYN), append(bytes.Clone(good[14:20]), 3, 3, 15, 0)...), ErrMalformed},
	} {
		if _, err := Parse(test.segment); !errors.Is(err, test.want) {
			t.Errorf("%s: %v, want %v", name, err, test.want)
		}
	}
	flipped := at(25, good[25]^1)
	if newFlow(t, local4, remote4).Verify(flipped) {
		t.Error("a changed byte passes the checksum")
	}
}

func TestIP(t *testing.T) {
	for _, pair := range [][2]netip.AddrPort{{remote4, local4}, {remote6, local6}} {
		sender := newFlow(t, pair[0], pair[1])
		receiver := newFlow(t, pair[1], pair[0])
		datagram := payload(777)
		frame := make([]byte, FrameOverhead+len(datagram))
		copy(frame[DatagramOffset:], datagram)
		packet := sender.PutIP(sender.Encode(frame, len(datagram), Header{Seq: 5}), 99)
		if len(packet) != sender.IPHeaderLen()+20+777 {
			t.Fatalf("packet of %d bytes", len(packet))
		}
		tcp, err := receiver.ParseIP(append(bytes.Clone(packet), 0, 0, 0)) // link layer padding
		if err != nil || !receiver.Verify(tcp) || len(tcp) != 797 {
			t.Fatalf("%v: %d bytes", err, len(tcp))
		}
		expect := func(name string, change func(b []byte) []byte, want error) {
			t.Helper()
			if _, err := receiver.ParseIP(change(bytes.Clone(packet))); !errors.Is(err, want) {
				t.Errorf("%s: %v, want %v", name, err, want)
			}
		}
		expect("cut short", func(b []byte) []byte { return b[:len(b)-1] }, ErrTruncated)
		expect("empty", func(b []byte) []byte { return nil }, ErrTruncated)
		expect("other port", func(b []byte) []byte { b[sender.IPHeaderLen()+3]++; return b }, ErrForeign)
		if pair[0].Addr().Is4() {
			fixed := func(b []byte) []byte {
				b[10], b[11] = 0, 0
				sum := ^fold(sum(b[:20], 0))
				b[10], b[11] = byte(sum>>8), byte(sum)
				return b
			}
			expect("fragment", func(b []byte) []byte { b[6] = 0x20; return fixed(b) }, ErrFragment)
			expect("header checksum", func(b []byte) []byte { b[8]--; return b }, ErrMalformed)
			expect("UDP", func(b []byte) []byte { b[9] = 17; return fixed(b) }, ErrForeign)
			expect("other address", func(b []byte) []byte { b[15]++; return fixed(b) }, ErrForeign)
		} else {
			expect("fragment header", func(b []byte) []byte { b[6] = 44; return b }, ErrFragment)
			expect("other address", func(b []byte) []byte { b[23]++; return b }, ErrForeign)
		}
	}
	if _, err := NewFlow(local4, remote6); err == nil {
		t.Error("a flow of two address families")
	}
}

// vector is a datagram and the TCP segment the original Mimic made of it.
// test/interop.py records them between two originals.
type vector struct {
	Source   string         `json:"source"`
	Src      netip.AddrPort `json:"src"`
	Dst      netip.AddrPort `json:"dst"`
	Datagram string         `json:"datagram"`
	Segment  string         `json:"segment"`
}

// TestOriginalVectors compares with segments of the original, both ways:
// what it sent must be read right, and what we make of the same datagram with
// the same header fields must be the same bytes. testdata has the short ones,
// recorded by test/interop.py between two originals (synthetic contents).
// MANBO_VECTORS names another recording.
func TestOriginalVectors(t *testing.T) {
	path := os.Getenv("MANBO_VECTORS")
	if path == "" {
		path = "testdata/vectors.json"
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var vectors []vector
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) == 0 {
		t.Fatal("no vectors")
	}
	families := map[bool]int{}
	for i, v := range vectors {
		datagram, err := hex.DecodeString(v.Datagram)
		if err != nil {
			t.Fatal(err)
		}
		segment, err := hex.DecodeString(v.Segment)
		if err != nil {
			t.Fatal(err)
		}
		flow := newFlow(t, v.Src, v.Dst)
		if !flow.Verify(segment) {
			t.Fatalf("vector %d (%s): checksum", i, v.Source)
		}
		parsed, err := Parse(bytes.Clone(segment))
		if err != nil {
			t.Fatalf("vector %d (%s): %v", i, v.Source, err)
		}
		header := parsed.Header
		if got := parsed.Datagram(); !bytes.Equal(got, datagram) {
			t.Fatalf("vector %d (%s): read %x, want %x", i, v.Source, got, datagram)
		}
		if got := encode(flow, datagram, header); !bytes.Equal(got, segment) {
			t.Fatalf("vector %d (%s), %d bytes:\n  ours %x\ntheirs %x", i, v.Source, len(datagram), got, segment)
		}
		families[v.Src.Addr().Is4()]++
	}
	t.Logf("%d vectors over IPv4, %d over IPv6", families[true], families[false])
}

func FuzzReceive(f *testing.F) {
	flow := newFlow(f, local4, remote4)
	f.Add(encode(newFlow(f, remote4, local4), payload(40), Header{Seq: 1}), 13)
	f.Add([]byte{0x45, 0, 0, 20}, 0)
	f.Fuzz(func(t *testing.T, data []byte, size int) {
		_, _ = flow.ParseIP(data)
		data = bytes.Clone(data)
		total := len(data)
		segment, err := Parse(data)
		if err != nil {
			return
		}
		session := NewSession(0, 1460, rand.Uint32)
		session.Hold(0, []byte("x"))
		session.Connect(0)
		length, parts := segment.Len(), 0
		for more := true; more; {
			var part Segment
			part, more = segment.Cut(size)
			session.Inbound(0, &part)
			parts += len(part.Datagram())
		}
		if length != parts || length > total {
			t.Fatalf("%d bytes of payload became %d", length, parts)
		}
	})
}

func FuzzRoundTrip(f *testing.F) {
	flow := newFlow(f, local6, remote6)
	f.Add([]byte("hello, datagram"), uint32(1), uint32(2), uint16(3))
	f.Fuzz(func(t *testing.T, datagram []byte, seq, ack uint32, window uint16) {
		if len(datagram) > 1400 {
			return
		}
		got := encode(flow, datagram, Header{Seq: seq, Ack: ack, Window: window})
		w, ok := mimictest.Read(local6.Addr(), remote6.Addr(), got)
		if !ok || !bytes.Equal(mimictest.Restore(w.Payload), datagram) {
			t.Fatalf("the model reads %x (checksum %v)", w.Payload, ok)
		}
	})
}

func BenchmarkEncode(b *testing.B) {
	flow := newFlow(b, local4, remote4)
	frame := make([]byte, FrameOverhead+1392)
	b.SetBytes(1392)
	b.ReportAllocs()
	for b.Loop() {
		flow.Encode(frame, 1392, Header{Seq: 1, Ack: 2, Window: 3})
	}
}

func BenchmarkReceive(b *testing.B) {
	flow := newFlow(b, local4, remote4)
	segment := encode(newFlow(b, remote4, local4), payload(1392), Header{Seq: 1})
	b.SetBytes(1392)
	b.ReportAllocs()
	for b.Loop() {
		flow.Verify(segment)
		parsed, _ := Parse(segment)
		parsed.Datagram()
	}
}
