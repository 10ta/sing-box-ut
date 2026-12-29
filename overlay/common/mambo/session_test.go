package mambo

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/sagernet/sing-box/common/mambo/mimictest"
)

// bench joins a session and the model of the accepting side over a perfect
// link, with a clock of its own.
type bench struct {
	t       *testing.T
	now     time.Duration
	flow    *Flow
	back    *Flow
	session *Session
	peer    *mimictest.Peer
	// segments on their way to the peer
	out [][]byte
	// datagrams the peer got
	got [][]byte
}

func newBench(t *testing.T) *bench {
	seed := uint32(12345)
	b := &bench{
		t: t, now: time.Hour, flow: newFlow(t, local4, remote4), back: newFlow(t, remote4, local4),
		peer: mimictest.NewPeer(remote4, local4),
	}
	b.session = NewSession(b.now, 1460, func() uint32 { seed = seed*1664525 + 1013904223; return seed })
	return b
}

func (b *bench) controls() (sent []Control) {
	sent = append(sent, b.session.Controls()...)
	for _, c := range sent {
		b.out = append(b.out, b.flow.EncodeControl(make([]byte, 0, FrameOverhead+16), c)[Headroom:])
	}
	return sent
}

func (b *bench) send(datagram []byte) Verdict {
	header, verdict := b.session.Outbound(b.now, datagram)
	b.controls()
	if verdict == Transmit {
		b.out = append(b.out, encode(b.flow, datagram, header))
	}
	return verdict
}

// receive gives one segment to the session.
func (b *bench) receive(raw []byte) (Event, []byte) {
	b.t.Helper()
	raw = bytes.Clone(raw)
	if !b.back.Verify(raw) {
		b.t.Fatal("checksum")
	}
	segment, err := Parse(raw)
	if err != nil {
		b.t.Fatal(err)
	}
	event := b.session.Inbound(b.now, &segment)
	b.controls()
	if event == Opened {
		for _, datagram := range b.session.TakeHeld(b.now) {
			b.send(datagram)
		}
	}
	if event == Deliver {
		return event, segment.Datagram()
	}
	return event, nil
}

// exchange delivers everything both ways until it is quiet.
func (b *bench) exchange() (events []Event) {
	b.t.Helper()
	for len(b.out) > 0 {
		out := b.out
		b.out = nil
		for _, segment := range out {
			replies, datagram := b.peer.Receive(segment)
			if datagram != nil {
				b.got = append(b.got, datagram)
			}
			for _, reply := range replies {
				event, _ := b.receive(reply)
				events = append(events, event)
			}
		}
	}
	return events
}

func (b *bench) want(state State) {
	b.t.Helper()
	if b.session.State() != state {
		b.t.Fatalf("state %v, want %v", b.session.State(), state)
	}
}

func (b *bench) establish() {
	b.t.Helper()
	if verdict := b.send([]byte("first")); verdict != Held {
		b.t.Fatalf("the first datagram: verdict %d", verdict)
	}
	b.exchange()
	b.want(Established)
	if len(b.got) != 1 || string(b.got[0]) != "first" {
		b.t.Fatalf("the peer got %q", b.got)
	}
	b.got = nil
}

func TestHandshake(t *testing.T) {
	b := newBench(t)
	var want [][]byte
	for i := range 3 {
		want = append(want, payload(1200+i))
		if verdict := b.send(want[i]); verdict != Held {
			t.Fatalf("verdict %d", verdict)
		}
	}
	if len(b.out) != 1 {
		t.Fatalf("%d segments for three datagrams, want one SYN", len(b.out))
	}
	b.exchange()
	b.want(Established)
	if len(b.got) != 3 {
		t.Fatalf("the peer got %d datagrams", len(b.got))
	}
	for i := range want {
		if !bytes.Equal(b.got[i], want[i]) {
			t.Fatalf("datagram %d is wrong", i)
		}
	}
	if held := b.session.TakeHeld(b.now); len(held) != 0 {
		t.Fatal("held datagrams are handed out twice")
	}
}

func TestDatagramsBothWays(t *testing.T) {
	b := newBench(t)
	b.establish()
	for n := range 1393 {
		want := payload(n)
		b.send(want)
		b.exchange()
		if len(b.got) != 1 || !bytes.Equal(b.got[0], want) {
			t.Fatalf("up, %d bytes: got %d datagrams", n, len(b.got))
		}
		b.got = nil
		event, got := b.receive(b.peer.Send(want))
		if event != Deliver || !bytes.Equal(got, want) {
			t.Fatalf("down, %d bytes: event %v", n, event)
		}
		b.exchange()
	}
}

// A lost or late datagram must not delay or drop another one.
func TestLossAndReordering(t *testing.T) {
	b := newBench(t)
	b.establish()
	var segments [][]byte
	for i := range 6 {
		segments = append(segments, b.peer.Send(payload(100+i)))
	}
	for _, i := range []int{0, 3, 1, 5} { // 2 and 4 are lost
		event, got := b.receive(segments[i])
		if event != Deliver || !bytes.Equal(got, payload(100+i)) {
			t.Fatalf("datagram %d: event %v", i, event)
		}
	}
	b.exchange()
	b.want(Established)
}

func TestLateSYNACK(t *testing.T) {
	b := newBench(t)
	b.send([]byte("first"))
	replies, _ := b.peer.Receive(b.out[0])
	again, _ := b.peer.Receive(b.out[0]) // the SYN was repeated: a second answer
	b.out = nil
	if event, _ := b.receive(replies[0]); event != Opened {
		t.Fatalf("event %v", event)
	}
	b.exchange()
	b.got = nil
	if event, _ := b.receive(again[0]); event != None {
		t.Fatalf("a late SYN-ACK: event %v", event)
	}
	b.exchange()
	b.want(Established)
	if len(b.got) != 0 {
		t.Fatalf("the peer got %q again", b.got)
	}
	b.send([]byte("second"))
	b.exchange()
	if len(b.got) != 1 {
		t.Fatal("the connection does not carry datagrams any more")
	}
}

func TestHandshakeTimeout(t *testing.T) {
	b := newBench(t)
	b.send([]byte("lost"))
	start := b.now
	syns, event := 1, None
	b.out = nil
	var sent []time.Duration
	for event == None {
		b.now += 100 * time.Millisecond
		event = b.session.Tick(b.now)
		for _, c := range b.controls() {
			if c.Flags == SYN {
				syns++
				sent = append(sent, b.now-start)
			}
		}
		if b.now-start > time.Minute {
			t.Fatal("no end")
		}
	}
	if event != TimedOut || b.now-start != 8*time.Second || syns != 10 {
		t.Fatalf("event %v after %v and %d SYNs, want a timeout after 8s and 10", event, b.now-start, syns)
	}
	if sent[0] != 300*time.Millisecond || sent[1] != 900*time.Millisecond || sent[2] != 1900*time.Millisecond {
		t.Fatalf("the SYN repeated after %v", sent)
	}
	if last := b.out[len(b.out)-1]; last[13] != RST {
		t.Fatal("no reset at the end")
	}
	// the pause between attempts grows and stays bounded
	for _, pause := range []time.Duration{5, 10, 20, 40, 40} {
		failed := b.now
		if verdict := b.send([]byte("x")); verdict != DropBackoff {
			t.Fatalf("verdict %d right after a failure", verdict)
		}
		for b.send([]byte("x")) == DropBackoff {
			b.now += time.Second
		}
		if got := b.now - failed; got != pause*time.Second {
			t.Fatalf("a pause of %v, want %vs", got, int(pause))
		}
		for b.session.Tick(b.now) == None {
			b.now += time.Second
			b.controls()
		}
	}
	// a success ends it; the datagrams from before are gone
	b.now += time.Minute
	b.out = nil
	b.establish()
}

func TestHeldIsBounded(t *testing.T) {
	b := newBench(t)
	held := 0
	for range 1000 {
		if b.send(payload(1392)) == Held {
			held++
		}
	}
	if held == 0 || held > maxHeld || held*1392 > maxHeldBytes {
		t.Fatalf("%d datagrams held", held)
	}
	b.now += maxHeldAge + time.Millisecond
	b.send([]byte("new"))
	b.exchange()
	b.want(Established)
	if len(b.got) != 1 || string(b.got[0]) != "new" {
		t.Fatalf("the peer got %d datagrams, want only the new one", len(b.got))
	}
}

func TestResetAndReconnect(t *testing.T) {
	b := newBench(t)
	b.establish()
	b.now += time.Minute
	b.peer = mimictest.NewPeer(remote4, local4) // restarted
	b.send([]byte("lost"))
	events := b.exchange()
	if len(events) != 1 || events[0] != Reset {
		t.Fatalf("events %v", events)
	}
	b.want(Idle)
	b.establish() // at once
	// a connection reset at birth is not opened again and again
	b.peer = mimictest.NewPeer(remote4, local4)
	b.send([]byte("lost"))
	b.exchange()
	if verdict := b.send([]byte("x")); verdict != DropBackoff {
		t.Fatalf("verdict %d", verdict)
	}
}

// The reset the peer sends for a segment that was on its way when it forgot
// the connection must not end the next attempt.
func TestStrayResetWhileConnecting(t *testing.T) {
	b := newBench(t)
	b.send([]byte("first"))
	stray := mimictest.Wire{Src: remote4, Dst: local4, Seq: 77, Flags: RST}.Bytes()
	b.out = nil
	for range 5 {
		if event, _ := b.receive(stray); event != None {
			t.Fatalf("event %v", event)
		}
	}
	if len(b.out) != 1 {
		t.Fatalf("%d SYNs for 5 resets, want 1", len(b.out))
	}
	b.exchange()
	b.want(Established)

	// a kernel without Mimic refuses in its own way
	b = newBench(t)
	b.send([]byte("first"))
	refusal := mimictest.Wire{Src: remote4, Dst: local4, Ack: b.session.seq, Flags: RST | ACK}.Bytes()
	if event, _ := b.receive(refusal); event != Refused {
		t.Fatalf("event %v", event)
	}
}

// The peer has a filter that opens connections too: after it lost its state,
// both sides may send a SYN.
func TestSimultaneousOpen(t *testing.T) {
	b := newBench(t)
	b.send([]byte("first"))
	b.out = nil
	syn := mimictest.Wire{Src: remote4, Dst: local4, Seq: 500, Flags: SYN, Window: 0xffff,
		Options: []byte{2, 4, 5, 180, 1, 3, 3, 12, 1, 1, 4, 2}}.Bytes()
	if event, _ := b.receive(syn); event != None || len(b.out) != 1 || b.out[0][13] != ACK {
		t.Fatalf("event %v, %d segments", event, len(b.out))
	}
	b.want(Accepting)
	ack := mimictest.Wire{Src: remote4, Dst: local4, Seq: 501, Ack: b.session.seq, Flags: ACK, Window: 0x3400}.Bytes()
	if event, _ := b.receive(ack); event != Opened {
		t.Fatalf("event %v", event)
	}
	b.want(Established)
	if len(b.out) != 2 {
		t.Fatalf("the held datagram did not go out")
	}
}

func TestIdleAnswersWithReset(t *testing.T) {
	b := newBench(t)
	stray := mimictest.Wire{Src: remote4, Dst: local4, Seq: 5, Ack: 42, Flags: ACK, Payload: payload(100)}.Bytes()
	for range 100 {
		if event, _ := b.receive(stray); event != None {
			t.Fatalf("event %v", event)
		}
	}
	if len(b.out) != 1 || b.out[0][13] != RST || !bytes.Equal(b.out[0][4:8], []byte{0, 0, 0, 42}) {
		t.Fatalf("%d segments for 100 strays, want one reset", len(b.out))
	}
}

// The reset that ends a connection carries its sequence number: a firewall on
// the way drops another one and keeps the connection.
func TestResetInSequence(t *testing.T) {
	b := newBench(t)
	b.establish()
	want := binary.BigEndian.AppendUint32(nil, b.session.seq)
	syn := mimictest.Wire{Src: remote4, Dst: local4, Seq: 9, Flags: SYN, Window: 0xffff}.Bytes()
	if event, _ := b.receive(syn); event != Reset {
		t.Fatalf("event %v", event)
	}
	if len(b.out) != 1 || b.out[0][13] != RST || !bytes.Equal(b.out[0][4:8], want) {
		t.Fatalf("%d segments, want one reset at %x", len(b.out), want)
	}
}

// 120 MB each way, one way at a time, use up every window several times.
func TestWindow(t *testing.T) {
	b := newBench(t)
	b.establish()
	datagram := payload(1392)
	const count = 120_000_000 / 1392
	probes := 0
	for i := range count {
		header, verdict := b.session.Outbound(b.now, datagram)
		if verdict != Transmit {
			t.Fatalf("datagram %d: verdict %d with %d left", i, verdict, b.session.peerWindow)
		}
		for _, c := range b.controls() {
			if c.Probe {
				probes++
			}
		}
		b.out = append(b.out, encode(b.flow, datagram, header))
		b.exchange()
		b.got = nil
		b.now += 50 * time.Microsecond
	}
	if probes > count/100 {
		t.Fatalf("%d probes for %d datagrams", probes, count)
	}
	updates := 0
	for i := range count {
		if event, _ := b.receive(b.peer.Send(datagram)); event != Deliver {
			t.Fatalf("datagram %d: event %v", i, event)
		}
		if b.peer.PeerWindow <= fullWindow/8 {
			t.Fatalf("datagram %d: the peer sees a window of %d", i, b.peer.PeerWindow)
		}
		updates += len(b.out)
		b.exchange()
	}
	if updates == 0 || updates > count/100 {
		t.Fatalf("%d window updates for %d datagrams", updates, count)
	}
	b.want(Established)
}

func TestWindowUsedUp(t *testing.T) {
	b := newBench(t)
	b.establish()
	b.session.peerWindow = 3000
	b.session.probed = false
	verdicts := map[Verdict]int{}
	for range 1000 { // the answers do not arrive
		verdicts[b.send(payload(1392))]++
		b.now += time.Millisecond
	}
	if verdicts[Transmit] != 2 || verdicts[DropWindow] != 998 {
		t.Fatalf("verdicts %v", verdicts)
	}
	probes := 0
	for _, segment := range b.out {
		if len(segment) == 21 {
			probes++
		}
	}
	if probes < 90 || probes > 101 {
		t.Fatalf("%d probes in a second, want one each 10ms", probes)
	}
	b.exchange()
	if verdict := b.send(payload(1392)); verdict != Transmit {
		t.Fatalf("verdict %d after an update", verdict)
	}
}

func TestPeerProbeAndKeepalive(t *testing.T) {
	b := newBench(t)
	b.establish()
	for i, segment := range []func() []byte{b.peer.Probe, b.peer.Keepalive} {
		b.out = nil
		if event, _ := b.receive(segment()); event != None || len(b.out) != 1 || b.out[0][13] != ACK {
			t.Fatalf("segment %d: event %v, %d answers", i, event, len(b.out))
		}
		b.exchange()
	}
	b.want(Established)
	if len(b.got) != 0 {
		t.Fatal("a control segment became a datagram")
	}
}

func TestKeepalive(t *testing.T) {
	b := newBench(t)
	b.establish()
	start := b.now
	run := func(answered bool) (sent int, event Event) {
		for event == None && b.now-start < 700*time.Second {
			b.now += time.Second
			event = b.session.Tick(b.now)
			sent += len(b.controls())
			if answered {
				b.exchange()
			}
			b.out = nil
		}
		return sent, event
	}
	// answered ones keep it up until nothing else came for 10 minutes
	sent, event := run(true)
	if event != Expired || b.now-start != 600*time.Second || sent != 4 {
		t.Fatalf("event %v after %v, %d segments; want idle after 600s, 3 keepalives and a reset", event, b.now-start, sent)
	}

	b = newBench(t)
	b.establish()
	start = b.now
	sent, event = run(false)
	if event != TimedOut || b.now-start != 220*time.Second || sent != 5 {
		t.Fatalf("event %v after %v, %d segments; want a timeout after 220s, 4 keepalives and a reset", event, b.now-start, sent)
	}
	b.want(Idle)
}

func TestIdleSessionExpires(t *testing.T) {
	b := newBench(t)
	b.now += idleAfter - time.Second
	if event := b.session.Tick(b.now); event != None {
		t.Fatalf("event %v too early", event)
	}
	b.now += time.Second
	if event := b.session.Tick(b.now); event != Expired {
		t.Fatalf("event %v", event)
	}
}

func TestRestartAndClose(t *testing.T) {
	b := newBench(t)
	b.establish()
	b.now += 8 * time.Hour
	b.session.Restart(b.now)
	b.controls()
	b.want(Idle)
	b.establish() // the peer still knew the old one; no pause
	b.session.Close()
	b.session.Close()
	if sent := b.controls(); len(sent) != 1 || sent[0].Flags != RST {
		t.Fatalf("closing twice sends %v", sent)
	}
	b.exchange()
	if b.peer.State != "" {
		t.Fatalf("the peer is still %q", b.peer.State)
	}
}
