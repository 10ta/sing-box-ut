package hachimi

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/sagernet/sing-box/common/tls"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/transport/hachimi/congestion"
	"github.com/sagernet/sing-quic/hysteria2"
	"github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/json/badoption"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

const testPassword = "hachimi-test"

type echoHandler struct{}

func (echoHandler) NewConnectionEx(ctx context.Context, conn net.Conn, source M.Socksaddr, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
	go func() {
		defer conn.Close()
		_, _ = io.Copy(conn, conn)
	}()
}

func (echoHandler) NewPacketConnectionEx(ctx context.Context, conn N.PacketConn, source M.Socksaddr, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
	go func() {
		defer conn.Close()
		for {
			buffer := buf.NewPacket()
			from, err := conn.ReadPacket(buffer)
			if err != nil {
				buffer.Release()
				return
			}
			if conn.WritePacket(buffer, from) != nil {
				return
			}
		}
	}()
}

func testCertificate(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "hachimi.test"},
		DNSNames:     []string{"hachimi.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
}

type testObfsMode struct {
	name, meow string
	adaptive   bool
	fec        bool
}

var testObfs = []testObfsMode{
	{name: "plain"},
	{name: "meow", meow: "meow-password"},
}

var adaptiveMode = testObfsMode{name: "adaptive", meow: "meow-password", adaptive: true}

var fecMode = testObfsMode{name: "fec", meow: "meow-password", fec: true}

// startService starts a hachimi service on loopback and returns its address.
func startService(t *testing.T, ctx context.Context, mode testObfsMode) M.Socksaddr {
	t.Helper()
	return startTestService(t, ctx, mode, echoHandler{}, nil)
}

func startTestService(t *testing.T, ctx context.Context, mode testObfsMode, handler ServerHandler, wrap func(net.PacketConn) net.PacketConn) M.Socksaddr {
	t.Helper()
	return startTestServiceAt(t, ctx, mode, handler, wrap, "127.0.0.1:0")
}

func startTestServiceAt(t *testing.T, ctx context.Context, mode testObfsMode, handler ServerHandler, wrap func(net.PacketConn) net.PacketConn, address string) M.Socksaddr {
	t.Helper()
	return startMeterService(t, ctx, mode, handler, wrap, address, 100, false)
}

func startMeterService(t *testing.T, ctx context.Context, mode testObfsMode, handler ServerHandler, wrap func(net.PacketConn) net.PacketConn, address string, mbps uint64, startup bool) M.Socksaddr {
	t.Helper()
	return startLoggedService(t, ctx, mode, handler, wrap, address, mbps, startup, log.NewNOPFactory().Logger(), false)
}

func startLoggedService(t *testing.T, ctx context.Context, mode testObfsMode, handler ServerHandler, wrap func(net.PacketConn) net.PacketConn, address string, mbps uint64, startup bool, logs logger.Logger, trace bool) M.Socksaddr {
	t.Helper()
	return startServiceWith(t, ctx, wrap, address, ServiceOptions{
		Logger:          logs,
		Trace:           trace,
		MeowPassword:    mode.meow,
		MeowAdaptiveMTU: mode.adaptive,
		MeowFEC:         mode.fec,
		Handler:         handler,
		Congestion:      congestion.Options{StreamStartup: startup, Limiter: congestion.NewRateLimiter(mbps * 1_000_000 / 8)},
	})
}

// startServiceWith fills in what all tests share.
func startServiceWith(t *testing.T, ctx context.Context, wrap func(net.PacketConn) net.PacketConn, address string, options ServiceOptions) M.Socksaddr {
	t.Helper()
	logger := log.NewNOPFactory().Logger()
	certificate, key := testCertificate(t)
	serverTLS, err := tls.NewServer(ctx, logger, option.InboundTLSOptions{
		Enabled:     true,
		ServerName:  "hachimi.test",
		Certificate: badoption.Listable[string]{certificate},
		Key:         badoption.Listable[string]{key},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = serverTLS.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { serverTLS.Close() })
	options.Context, options.TLSConfig, options.UDPTimeout = ctx, serverTLS, time.Minute
	service, err := NewService[int](options)
	if err != nil {
		t.Fatal(err)
	}
	service.UpdateUsers([]int{0}, []string{testPassword})
	packetConn, err := net.ListenPacket("udp", address)
	if err != nil {
		t.Fatal(err)
	}
	if wrap != nil {
		packetConn = wrap(packetConn)
	}
	if err = service.Start(packetConn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		service.Close()
		packetConn.Close()
	})
	return M.SocksaddrFromNet(packetConn.LocalAddr())
}

func clientTLS(t *testing.T, ctx context.Context) tls.Config {
	t.Helper()
	config, err := tls.NewClientWithOptions(tls.ClientOptions{
		Context:       ctx,
		Logger:        log.NewNOPFactory().Logger(),
		ServerAddress: "hachimi.test",
		Options:       option.OutboundTLSOptions{Enabled: true, ServerName: "hachimi.test", Insecure: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	return config
}

type streamDialer interface {
	DialConn(ctx context.Context, destination M.Socksaddr) (net.Conn, error)
	ListenPacket(ctx context.Context) (net.PacketConn, error)
}

func checkEcho(t *testing.T, ctx context.Context, client streamDialer) {
	t.Helper()
	conn, err := client.DialConn(ctx, M.ParseSocksaddr("echo.test:80"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	payload := make([]byte, 4<<20)
	_, _ = rand.Read(payload)
	writeErr := make(chan error, 1)
	go func() {
		_, err := conn.Write(payload)
		writeErr <- err
	}()
	echoed := make([]byte, len(payload))
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	if _, err = io.ReadFull(conn, echoed); err != nil {
		t.Fatal("read echo: ", err)
	}
	if err = <-writeErr; err != nil {
		t.Fatal("write: ", err)
	}
	if !bytes.Equal(payload, echoed) {
		t.Fatal("TCP echo differs")
	}

	packetConn, err := client.ListenPacket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer packetConn.Close()
	destination := M.ParseSocksaddr("1.2.3.4:53")
	reply := make(chan []byte, 1)
	go func() {
		buffer := make([]byte, 2048)
		n, _, err := packetConn.ReadFrom(buffer)
		if err == nil {
			reply <- buffer[:n]
		}
	}()
	for range 5 {
		if _, err = packetConn.WriteTo([]byte("ping"), destination); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-reply:
			if string(got) != "ping" {
				t.Fatalf("UDP echo %q", got)
			}
			return
		case <-time.After(time.Second):
		}
	}
	t.Fatal("no UDP echo")
}

func TestHachimiLoopback(t *testing.T) {
	for _, mode := range testObfs {
		t.Run(mode.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			server := startService(t, ctx, mode)
			client, err := NewClient(ClientOptions{
				Context:       ctx,
				Dialer:        N.SystemDialer,
				Logger:        log.NewNOPFactory().Logger(),
				ServerAddress: server,
				MeowPassword:  mode.meow,
				ChromeParrot:  mode.meow != "", // default in the outbound
				Password:      testPassword,
				TLSConfig:     clientTLS(t, ctx),
			})
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseWithError(io.EOF)
			checkEcho(t, ctx, client)
		})
	}
}

// The wire format is Hysteria 2's: sing-quic's own client works against a
// hachimi server (its Brutal request is ignored, the server stays hachimi).
func TestHysteria2ClientCompatible(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := startService(t, ctx, testObfsMode{})
	client, err := hysteria2.NewClient(hysteria2.ClientOptions{
		Context:       ctx,
		Dialer:        N.SystemDialer,
		Logger:        log.NewNOPFactory().Logger(),
		ServerAddress: server,
		SendBPS:       10_000_000,
		ReceiveBPS:    10_000_000,
		Password:      testPassword,
		TLSConfig:     clientTLS(t, ctx),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseWithError(io.EOF)
	checkEcho(t, ctx, client)
}
