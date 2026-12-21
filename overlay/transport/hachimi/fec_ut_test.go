package hachimi

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math/rand"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/sagernet/sing-box/log"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// lossyConn drops a share of the datagrams the server sends and delays the
// rest, in order, by a fixed time: a lossy downlink.
type lossyConn struct {
	net.PacketConn
	loss  float64
	delay time.Duration

	mu     sync.Mutex
	rand   *rand.Rand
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
	drop := c.rand.Float64() < c.loss
	if drop {
		c.lost++
	}
	c.mu.Unlock()
	if drop {
		return len(b), nil
	}
	select {
	case c.queue <- lossyDatagram{append([]byte(nil), b...), addr, time.Now().Add(c.delay)}:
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
