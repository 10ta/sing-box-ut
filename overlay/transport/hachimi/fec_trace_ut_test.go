package hachimi

import (
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFECTraceBytes(t *testing.T) {
	var s FECStats
	s.wrote(fecSourceFrame|fecReportFlag, 140, 140, nil)
	s.wrote(fecRepairFrame, 150, 150, nil)
	s.wrote(fecPlainFrame, 60, 60, nil)
	s.wrote(fecTallyFrame, 91, 91, nil)
	s.wrote(fecSourceFrame, 140, 0, io.ErrClosedPipe)
	s.wrote(fecRepairFrame, 150, 149, nil)
	if got := s.tx.sample().String(); got != "140/150/60/91" || s.writeErrors.Load() != 2 {
		t.Fatalf("tx %s, errors %d", got, s.writeErrors.Load())
	}
}

// Use real UDP sockets and both wrappers. A report rides a source once;
// rebuilt packets never pass through the socket a second time.
func TestFECTraceUDP(t *testing.T) {
	for _, tc := range []struct {
		name    string
		in, out bool
	}{
		{"neither", false, false}, {"inbound", true, false}, {"outbound", false, true}, {"both", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) { testFECTraceUDP(t, tc.in, tc.out) })
	}
}

func testFECTraceUDP(t *testing.T, inbound, outbound bool) {
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	srv := newFECServerConn(server, "test", inbound)
	defer srv.Close()
	sock, err := net.DialUDP("udp4", nil, server.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	cli := newFECClientConn(sock, "test", nil, outbound)
	defer cli.Close()
	deadline := time.Now().Add(3 * time.Second)
	if err := cli.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	cli.stats.reportDue.Store(true)
	if _, err := cli.Write(make([]byte, 200)); err != nil {
		t.Fatal(err)
	}
	var buf [512]byte
	n, addr, err := srv.ReadFrom(buf[:])
	if err != nil || n != 200 {
		t.Fatalf("read source: %d, %v", n, err)
	}
	if _, err := srv.WriteTo(buf[:40], addr); err != nil {
		t.Fatal(err)
	}
	if n, err := cli.Read(buf[:]); err != nil || n != 40 {
		t.Fatalf("read plain: %d, %v", n, err)
	}
	peer, ok := srv.PeerStats(addr)
	if !ok {
		t.Fatal("no peer")
	}
	cli.recv.collect(map[int][]byte{0: {1}})
	for _, side := range []struct {
		name     string
		enabled  bool
		up, down fecByteSample
	}{
		{"inbound", inbound, peer.rx.sample(), peer.tx.sample()},
		{"outbound", outbound, cli.stats.tx.sample(), cli.stats.rx.sample()},
	} {
		var up, down fecByteSample
		if side.enabled {
			up.source = 200 + meowOverhead + fecPrefix + fecSourceBody + fecReportSize
			down.plain = 40 + meowOverhead + fecPrefix
			down.tally = uint64(meowOverhead + fecPrefix + fecTallySize + fecAbilitiesSize)
			// The client sends a tally on receiving the plain response. The
			// server hasn't read it yet, so only the client counts it here.
			if side.name == "outbound" {
				up.tally = down.tally
				// On a slow machine its flush timer has already sent the repair.
				up.repair = side.up.repair
			}
		}
		if side.up != up || side.down != down {
			t.Fatalf("%s up/down %s %s, want %s %s", side.name, side.up, side.down, up, down)
		}
	}
	var w connWatch
	w.tracePath(cli)
	if (w.beginDownloadTrace() != nil) != outbound {
		t.Fatal("unexpected trace state")
	}
}

func TestFECDownloadTrace(t *testing.T) {
	var s FECStats
	path := &fecTracePath{stats: &s}
	now := time.Unix(10, 0)
	s.rx.add(fecSourceFrame, 1000)
	s.Rebuilt.Store(3)
	d := &fecDownloadTrace{path: path, start: now.Add(-time.Second), rx: s.rx.sample(), rebuilt: s.Rebuilt.Load()}
	if d.line(path, now) != "" {
		t.Fatal("empty stream")
	}
	d.read.Add(100 << 10)
	s.rx.add(fecSourceFrame, 800)
	s.rx.add(fecRepairFrame, 400)
	s.Rebuilt.Add(2)
	if line := d.line(path, now); !strings.Contains(line, "read=102400B") || !strings.Contains(line, "rx=800/400/0/0 rebuilt=2") {
		t.Fatal(line)
	}
	if d.line(path, now.Add(time.Millisecond)) != "" {
		t.Fatal("not rate limited")
	}
	if line := d.line(&fecTracePath{stats: &s}, now); !strings.Contains(line, "path_changed") || strings.Contains(line, "rx=") {
		t.Fatal(line)
	}
	var wg sync.WaitGroup
	emitted := make(chan string, 16)
	for range 16 {
		wg.Go(func() {
			if line := d.line(path, now.Add(time.Second)); line != "" {
				emitted <- line
			}
		})
	}
	wg.Wait()
	if len(emitted) != 1 {
		t.Fatalf("logged %d simultaneous closes", len(emitted))
	}
}
