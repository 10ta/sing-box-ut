package hachimi

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/transport/hachimi/fec"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// lossyConn drops a share of the datagrams the server sends and delays the
// rest, in order, by a fixed time: a lossy downlink.
type lossyConn struct {
	net.PacketConn
	loss  float64
	delay time.Duration
	rate  float64 // bytes per second the port passes; 0: any

	mu     sync.Mutex
	rand   *rand.Rand
	free   time.Time // when the port has sent all it holds
	full   int       // dropped by the port
	dark   time.Time // until when the path drops everything
	sent   int
	lost   int
	queue  chan lossyDatagram
	closed chan struct{}
	once   sync.Once
}

type lossyDatagram struct {
	data []byte
	addr net.Addr
	due  time.Time
}

func newLossyConn(conn net.PacketConn, loss float64, delay time.Duration, seed int64) *lossyConn {
	c := &lossyConn{PacketConn: conn, loss: loss, delay: delay, rand: rand.New(rand.NewSource(seed)), queue: make(chan lossyDatagram, 8192), closed: make(chan struct{})}
	go c.run()
	return c
}

func (c *lossyConn) run() {
	for {
		select {
		case <-c.closed:
			return
		case d := <-c.queue:
			if wait := time.Until(d.due); wait > 0 {
				time.Sleep(wait)
			}
			_, _ = c.PacketConn.WriteTo(d.data, d.addr)
		}
	}
}

func (c *lossyConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	c.mu.Lock()
	c.sent++
	out := time.Now()
	if c.rate > 0 {
		const buffer = 20 * time.Millisecond
		if c.free.After(out) {
			if c.free.Sub(out) > buffer {
				c.full++
				c.mu.Unlock()
				return len(b), nil
			}
			out = c.free
		}
		out = out.Add(time.Duration(float64(len(b)+28) / c.rate * float64(time.Second)))
		c.free = out
	}
	drop := c.rand.Float64() < c.loss
	drop = drop || time.Now().Before(c.dark)
	if drop {
		c.lost++
	}
	c.mu.Unlock()
	if drop {
		return len(b), nil
	}
	select {
	case c.queue <- lossyDatagram{append([]byte(nil), b...), addr, out.Add(c.delay)}:
	default: // a full queue is a full buffer
	}
	return len(b), nil
}

func (c *lossyConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.PacketConn.Close()
}

func (c *lossyConn) counts() (sent, lost int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sent, c.lost
}

func fecPayloadByte(i int) byte { return byte(i*7 + i>>8) }

// sizeHandler answers a 4-byte size with that many pattern bytes.
type sizeHandler struct{ echoHandler }

func (sizeHandler) NewConnectionEx(_ context.Context, c net.Conn, _, _ M.Socksaddr, _ N.CloseHandlerFunc) {
	go func() {
		defer c.Close()
		var header [4]byte
		if _, err := io.ReadFull(c, header[:]); err != nil {
			return
		}
		payload := make([]byte, binary.BigEndian.Uint32(header[:]))
		for i := range payload {
			payload[i] = fecPayloadByte(i)
		}
		_, _ = c.Write(payload)
	}()
}

func fecDownload(ctx context.Context, client *Client, size int) (time.Duration, error) {
	start := time.Now()
	c, err := client.DialConn(ctx, M.ParseSocksaddr("size.test:80"))
	if err != nil {
		return 0, err
	}
	defer c.Close()
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(size))
	if _, err = c.Write(header[:]); err != nil {
		return 0, err
	}
	got := make([]byte, size)
	if _, err = io.ReadFull(c, got); err != nil {
		return 0, err
	}
	for i, b := range got {
		if b != fecPayloadByte(i) {
			return 0, fmt.Errorf("byte %d corrupted", i)
		}
	}
	return time.Since(start), nil
}

// Downloads over a downlink that loses 13% of datagrams, with and without
// fec. Checks the data and that fec rebuilt packets; logs the times, which
// are a measurement, not an assertion.
func TestMeowFECLoss(t *testing.T) {
	const loss, delay = 0.13, 30 * time.Millisecond
	sizes := []int{100 << 10, 1 << 20}
	for _, withFEC := range []bool{false, true} {
		t.Run(fmt.Sprint("fec=", withFEC), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			mode := testObfsMode{name: "meow", meow: "meow-password", fec: withFEC}
			var lossy *lossyConn
			server := startMeterService(t, ctx, mode, sizeHandler{}, func(conn net.PacketConn) net.PacketConn {
				lossy = newLossyConn(conn, loss, delay, 1)
				return lossy
			}, "127.0.0.1:0", 200, false)
			client, err := NewClient(ClientOptions{
				Context:       ctx,
				Dialer:        N.SystemDialer,
				Logger:        log.NewNOPFactory().Logger(),
				ServerAddress: server,
				MeowPassword:  mode.meow,
				MeowFEC:       withFEC,
				ChromeParrot:  true,
				Password:      testPassword,
				TLSConfig:     clientTLS(t, ctx),
			})
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseWithError(io.EOF)
			for _, size := range sizes {
				for round := 0; round < 3; round++ {
					elapsed, err := fecDownload(ctx, client, size)
					if err != nil {
						t.Fatalf("%d bytes: %v", size, err)
					}
					t.Logf("fec=%v %7d bytes round %d: %v", withFEC, size, round, elapsed.Round(time.Millisecond))
				}
			}
			sent, lost := lossy.counts()
			t.Logf("fec=%v downlink datagrams %d, dropped %d", withFEC, sent, lost)
			if withFEC {
				fecConn := client.fecConn.Load()
				if fecConn == nil {
					t.Fatal("client did not use fec")
				}
				t.Logf("client %s", fecConn.stats.String())
				if fecConn.stats.Rebuilt.Load() == 0 {
					t.Fatal("fec rebuilt nothing on a lossy downlink")
				}
			}
		})
	}
}

// Downloads through a 50 Mbit/s port: what repairs leave to data on a path
// that loses 17%, and what a short outage does on one that loses 4%, where
// data alone nearly fills the port. "slow" loses 20.7% and codes repairs at the
// pace of a 2 GHz arm64 server, as in the field when loss is at its worst.
// Logs times; run with HACHIMI_METER=1 and without -race.
func TestMeowFECPort(t *testing.T) {
	if os.Getenv("HACHIMI_METER") != "1" {
		t.Skip("set HACHIMI_METER=1 for the full-port measurement")
	}
	fecEncode = func(sources [][]byte, c []byte) []byte {
		done := time.Now().Add(time.Duration(len(sources)) * 1900 * time.Nanosecond)
		coded := fec.Encode(sources, c)
		for time.Now().Before(done) {
		}
		return coded
	}
	largest, aim := fecLargest, fecAim
	defer func() { fecEncode, fecLargest, fecAim = fec.Encode, largest, aim }()
	for _, v := range []struct {
		largest int
		aim     float64
	}{{64, 0.995}, {128, 0.995}, {128, 0.97}, {192, 0.995}, {192, 0.97}} {
		fecLargest, fecAim = v.largest, v.aim
		t.Run(fmt.Sprintf("%d/%g/evening", v.largest, v.aim), func(t *testing.T) {
			testMeowFECPort(t, 0.207, 0, 10e6, 1e6)
		})
		t.Run(fmt.Sprintf("%d/%g/day", v.largest, v.aim), func(t *testing.T) {
			testMeowFECPort(t, 0.04, 30*time.Millisecond, 10e6, 1e6)
		})
	}
}

// outage: how long the path drops everything at the start of every eighth
// download of 1 MB.
func testMeowFECPort(t *testing.T, loss float64, outage time.Duration, sizes ...int) {
	const delay = 100 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	mode := testObfsMode{name: "meow", meow: "meow-password", fec: true}
	var link *lossyConn
	server := startMeterService(t, ctx, mode, sizeHandler{}, func(conn net.PacketConn) net.PacketConn {
		link = newLossyConn(conn, loss, delay, 1)
		link.rate = 50e6 / 8
		return link
	}, "127.0.0.1:0", 50, false)
	client, err := NewClient(ClientOptions{
		Context:       ctx,
		Dialer:        N.SystemDialer,
		Logger:        log.NewNOPFactory().Logger(),
		ServerAddress: server,
		MeowPassword:  mode.meow,
		MeowFEC:       true,
		ChromeParrot:  true,
		Password:      testPassword,
		TLSConfig:     clientTLS(t, ctx),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseWithError(io.EOF)
	for _, size := range sizes {
		var stats *FECStats
		if conn := client.fecConn.Load(); conn != nil {
			stats = &conn.stats
		}
		var sources, repairs uint64
		if stats != nil {
			sources, repairs = stats.SourcesReceived.Load(), stats.RepairsReceived.Load()
		}
		var times []time.Duration
		rounds := 8
		if size < 10e6 {
			rounds = 24 // an extra round trip is rare: count more of them
		}
		link.mu.Lock()
		full, sent := link.full, link.sent
		link.mu.Unlock()
		for i := range rounds {
			if size < 10e6 && i%8 == 2 {
				link.mu.Lock()
				link.dark = time.Now().Add(outage)
				link.mu.Unlock()
			}
			elapsed, err := fecDownload(ctx, client, size)
			if err != nil {
				t.Fatalf("%d bytes: %v", size, err)
			}
			times = append(times, elapsed.Round(time.Millisecond))
			time.Sleep(100 * time.Millisecond)
		}
		share := 0.0
		if stats != nil {
			share = 100 * float64(stats.RepairsReceived.Load()-repairs) / float64(stats.SourcesReceived.Load()-sources)
		}
		sorted := slices.Clone(times)
		slices.Sort(sorted)
		median, waited := sorted[rounds/2], 0
		for _, elapsed := range times {
			if elapsed > median+delay*3/4 {
				waited++
			}
		}
		link.mu.Lock()
		over := 100 * float64(link.full-full) / float64(link.sent-sent)
		link.mu.Unlock()
		t.Logf("%s port %8d bytes: median %v, net %.1f Mbit/s, %d of %d waited, port dropped %.1f%%, repairs %.0f%% of sources, %v",
			t.Name(), size, median, float64(size)*8/1e6/(median-delay).Seconds(), waited, rounds, over, share, times)
	}
	// Small requests beside a download: what waiting for repairs costs them.
	stop := make(chan struct{})
	bulk := make(chan struct{})
	go func() {
		defer close(bulk)
		for {
			select {
			case <-stop:
				return
			default:
				if _, err := fecDownload(ctx, client, 10e6); err != nil {
					return
				}
			}
		}
	}()
	time.Sleep(500 * time.Millisecond)
	var small []time.Duration
	for range 100 {
		elapsed, err := fecDownload(ctx, client, 2000)
		if err != nil {
			t.Fatal(err)
		}
		small = append(small, elapsed.Round(time.Millisecond))
	}
	close(stop)
	<-bulk
	slices.Sort(small)
	t.Logf("%s small requests beside a download: median %v p90 %v p98 %v", t.Name(), small[50], small[90], small[98])
	link.mu.Lock()
	t.Logf("port sent %d, dropped %d at the port and %d on the path", link.sent, link.full, link.lost)
	link.mu.Unlock()
}

// Without loss, fec must be transparent: the echo check passes unchanged.
func TestMeowFECEcho(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	mode := testObfsMode{name: "meow", meow: "meow-password", fec: true}
	server := startMeterService(t, ctx, mode, echoHandler{}, nil, "127.0.0.1:0", 200, false)
	client, err := NewClient(ClientOptions{
		Context:       ctx,
		Dialer:        N.SystemDialer,
		Logger:        log.NewNOPFactory().Logger(),
		ServerAddress: server,
		MeowPassword:  mode.meow,
		MeowFEC:       true,
		ChromeParrot:  true,
		Password:      testPassword,
		TLSConfig:     clientTLS(t, ctx),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseWithError(io.EOF)
	checkEcho(t, ctx, client)
}

// The estimate converges on a steady share and follows a change within a
// few hundred frames, not lossSpan of them.
func TestFECLossEstimate(t *testing.T) {
	random := rand.New(rand.NewSource(2))
	var l lossEstimate
	for i := 0; i < 4000; i++ {
		l.add(random.Float64() < 0.13)
	}
	if l.share < 0.09 || l.share > 0.17 {
		t.Fatalf("steady 13%%: estimate %.3f", l.share)
	}
	for i := 0; i < 300; i++ {
		l.add(random.Float64() < 0.4)
	}
	if l.share < 0.3 || l.share > 0.5 {
		t.Fatalf("300 frames into 40%% loss: estimate %.3f", l.share)
	}
	if v := sizedLoss(packLoss(0.13, 512)); v < 0.13 || v > 0.15 {
		t.Fatalf("margin of 13%% over 512: %.4f", v)
	}
}

// A full generation survives a loss somewhat above the average it was sized
// for: 25% of its frames where 17% was reported (field: failing generations
// had lost a quarter).
func TestFECSurvivesLossAboveAverage(t *testing.T) {
	random := rand.New(rand.NewSource(3))
	// Computed, not counted from a sender's frames: a slow run lets the
	// quiet timer close generations early.
	repairs := fec.RepairsFor(fecMaxSources, sizedLoss(packLoss(0.17, 512)), fecSure)
	short := 0
	const trials = 20000
	for range trials {
		lost := 0
		for range fecMaxSources + repairs {
			if random.Float64() < 0.25 {
				lost++
			}
		}
		if lost > repairs {
			short++
		}
	}
	share := float64(short) / trials
	t.Logf("%d repairs for %d sources at a reported 17%%; short in %.1f%% of generations at 25%%", repairs, fecMaxSources, share*100)
	if share > 0.2 {
		t.Errorf("short in %.1f%% of generations at 25%% loss, want at most 20%%", share*100)
	}
	if repairs > fecMaxSources/2 {
		t.Errorf("%d repairs for %d sources, want at most half", repairs, fecMaxSources)
	}
}

// Arrivals count the numbers that never came, not the ones that came late,
// across the 16-bit wrap.
func TestFECArrivals(t *testing.T) {
	var a fecArrivals
	seq := uint16(65000)
	lost := 0
	for i := 0; i < 3000; i++ {
		switch {
		case i%10 == 3:
			lost++ // never sent on
		case i%10 == 5:
			a.arrive(seq + 1) // overtakes the next one
			a.arrive(seq)
			seq++
		default:
			a.arrive(seq)
		}
		seq++
	}
	if a.est.share < 0.08 || a.est.share > 0.12 {
		t.Fatalf("one in ten lost: estimate %.3f (%d lost)", a.est.share, lost)
	}
}

// Frames from a sender reach a receiver over a lossy hop: lost sources come
// back, small packets go plain, and the receiver's report sizes the
// sender's repairs.
func TestFECFrames(t *testing.T) {
	random := rand.New(rand.NewSource(3))
	var aStats, bStats FECStats
	var mu sync.Mutex
	var delivered [][]byte
	written := 0
	b := newFECReceiver(&bStats, nil)
	a := newFECSender(func(frame []byte) error {
		mu.Lock()
		defer mu.Unlock()
		written++
		if random.Float64() < 0.13 {
			return nil
		}
		packet, rebuilt := b.receive(append([]byte(nil), frame...))
		if packet != nil {
			delivered = append(delivered, packet)
		}
		delivered = append(delivered, rebuilt...)
		return nil
	}, &aStats)
	defer a.close()
	// quiet waits until the open generation closed and every numbered frame
	// was written: repairs still on their way while the next packets go out
	// would arrive late and count as lost.
	quiet := func() {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(fecQuiet) {
			a.mu.Lock()
			mu.Lock()
			done := len(a.sources) == 0 && a.unsent == 0 && written == int(a.seq)
			mu.Unlock()
			a.mu.Unlock()
			if done {
				return
			}
		}
		t.Fatal("the sender did not fall quiet")
	}
	const n = 2000
	for i := 0; i < n; i++ {
		size := 1000
		if i%5 == 0 {
			size = 40
		}
		p := make([]byte, size)
		binary.BigEndian.PutUint32(p, uint32(i))
		if err := a.send(p); err != nil {
			t.Fatal(err)
		}
		// The peer's reports ride on its own frames; hand them over here.
		if bStats.reportDue.Swap(false) {
			aStats.told.Store(bStats.measured.Load())
		}
		if i%64 == 63 {
			quiet()
		}
	}
	quiet()
	mu.Lock()
	defer mu.Unlock()
	seen := make(map[uint32]bool)
	for _, p := range delivered {
		seen[binary.BigEndian.Uint32(p)] = true
	}
	missing := 0
	for i := 0; i < n; i++ {
		if !seen[uint32(i)] && i%5 != 0 {
			missing++
		}
	}
	share, _ := unpackLoss(aStats.told.Load())
	t.Logf("%s; protected packets missing %d of %d; reported loss %.3f", aStats.String(), missing, n*4/5, share)
	if aStats.PlainSent.Load() != n/5 {
		t.Fatalf("%d plain frames, want %d", aStats.PlainSent.Load(), n/5)
	}
	if share < 0.08 || share > 0.18 {
		t.Fatalf("reported loss %.3f at 13%%", share)
	}
	if bStats.Rebuilt.Load() == 0 || missing > n/20 {
		t.Fatalf("rebuilt %d, %d protected packets still missing", bStats.Rebuilt.Load(), missing)
	}
}

// The packet that fills a generation does not wait for its repairs to be coded,
// and the repairs all go, numbered in the order they are sent.
func TestFECCodesAside(t *testing.T) {
	var stats FECStats
	stats.told.Store(packLoss(0.2, 512))
	var mu sync.Mutex
	var numbers []uint16
	repairs := make(map[uint32]int)
	s := newFECSender(func(frame []byte) error {
		mu.Lock()
		defer mu.Unlock()
		numbers = append(numbers, binary.BigEndian.Uint16(frame[1:]))
		if frame[0] == fecRepairFrame {
			repairs[binary.BigEndian.Uint32(frame[fecPrefix:])]++
		}
		return nil
	}, &stats)
	defer s.close()
	start := make(chan struct{})
	s.encode = func(sources [][]byte, c []byte) []byte {
		<-start
		return fec.Encode(sources, c)
	}
	s.mu.Lock()
	s.timer.Stop()
	s.mu.Unlock()
	sent := make(chan error, 1)
	go func() {
		for range 3 * fecMaxSources {
			if err := s.send(make([]byte, 1000)); err != nil {
				sent <- err
				return
			}
		}
		sent <- nil
	}()
	select {
	case err := <-sent:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("sending waits for repairs to be coded")
	}
	close(start)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		s.mu.Lock()
		done := s.unsent == 0 && !s.coding && len(s.sources) == 0
		s.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("repairs still to be sent after 10 s")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	total := 0
	for _, n := range repairs {
		total += n
	}
	if total < 3*16 || len(numbers) != 3*fecMaxSources+total {
		t.Fatalf("%d frames with %d repairs for %d sources", len(numbers), total, 3*fecMaxSources)
	}
	seen := make(map[uint16]bool)
	for _, n := range numbers {
		if seen[n] || int(n) >= len(numbers) {
			t.Fatalf("number %d twice or out of range", n)
		}
		seen[n] = true
	}
}

// The tally tells how losses came and which generations stayed incomplete,
// and survives the frame that carries it to the peer.
func TestFECTally(t *testing.T) {
	var a fecArrivals
	seq := uint16(65500)
	for _, lost := range []int{1, 3, 5, 40, 1} {
		for i := 0; i < 20; i++ {
			a.arrive(seq)
			seq++
		}
		seq += uint16(lost)
	}
	for i := 0; i < 2*fecReorder; i++ {
		a.arrive(seq)
		seq++
	}
	a.arrive(seq - 60) // long counted: only late
	if got := a.tally; got.lost != 50 || got.runs != [6]uint32{2, 1, 1, 0, 0, 1} || got.late != 1 || got.arrived < 100 {
		t.Fatalf("tally %s", &got)
	}

	var stats, peerStats FECStats
	r := newFECReceiver(&stats, nil)
	var number uint16
	source := func(gen uint32, index byte) {
		frame := binary.BigEndian.AppendUint16([]byte{fecSourceFrame}, number)
		number++
		frame = append(binary.BigEndian.AppendUint32(frame, gen), index, 1, 2, 3)
		r.receive(frame)
	}
	source(0, 0) // generation 0: sources 1 and 2 missing, no repair came
	source(0, 3)
	source(1, 0) // generation 1: three of four missing, one repair
	sources := [][]byte{{1, 2, 3}, {1, 2, 3}, {1, 2, 3}, {1, 2, 3}}
	repair := binary.BigEndian.AppendUint16([]byte{fecRepairFrame}, number)
	number++
	repair = append(binary.BigEndian.AppendUint32(repair, 1), 4, 0, 0)
	r.receive(append(repair, fec.Encode(sources, fec.Coefficients(1, 0, 4))...))
	for gen := uint32(2); gen < 2+fecKeepGenerations; gen++ {
		source(gen, 0)
	}
	tally := r.dueTally(time.Now())
	if tally == nil || tally.bare != 2 || tally.shortGenerations != 1 || tally.shortMissing != 3 {
		t.Fatalf("tally %s", tally)
	}
	if r.dueTally(time.Now()) != nil {
		t.Fatal("a second tally at once")
	}
	peer := newFECReceiver(&peerStats, nil)
	defer func() {
		if peer.dueTally(time.Now()) != nil {
			t.Error("a tally called for a tally")
		}
	}()
	newFECSender(func(frame []byte) error {
		if packet, rebuilt := peer.receive(frame); packet != nil || rebuilt != nil {
			t.Error("a tally delivered a packet")
		}
		return nil
	}, &stats).sendTally(tally)
	if got := peerStats.peer.Load(); got == nil || *got != *tally {
		t.Fatalf("peer read %v, want %v", got, tally)
	}
}
