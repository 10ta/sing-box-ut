//go:build with_quic

package http

import (
	"context"
	stdTLS "crypto/tls"
	"net"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sagernet/quic-go"
	"github.com/sagernet/sing-box/common/quicparams"
	"github.com/sagernet/sing-box/common/tls"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// installedCongestion names the type of the congestion control that a
// connection uses in the end. quic-go has no getter for it.
func installedCongestion(t *testing.T, conn *quic.Conn) string {
	t.Helper()
	handler := reflect.ValueOf(conn).Elem().FieldByName("sentPacketHandler")
	if !handler.IsValid() {
		t.Fatal("quic.Conn has no field sentPacketHandler any more")
	}
	installed := handler.Elem().Elem().FieldByName("injectedCongestion")
	if !installed.IsValid() {
		t.Fatal("quic-go has no field injectedCongestion any more")
	}
	if installed.IsNil() {
		return ""
	}
	return installed.Elem().FieldByName("CongestionControl").Elem().Type().String()
}

// What quic_params asks for must outlast the congestion control that upstream
// installs on its HTTP/3 connections by itself.
func TestHTTP3CongestionIsInstalledLast(t *testing.T) {
	certificate, err := tls.GenerateKeyPair(nil, nil, time.Now, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := quic.ListenAddr("127.0.0.1:0", &stdTLS.Config{
		Certificates: []stdTLS.Certificate{*certificate},
		NextProtos:   []string{"h3"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	for _, testCase := range []struct {
		options *option.QUICParamsOptions
		want    string
	}{
		{&option.QUICParamsOptions{Congestion: "brutal", UpMbps: 20}, "*congestion.BrutalSender"},
		{&option.QUICParamsOptions{Congestion: "bbr", BBRProfile: "aggressive"}, "*congestion.bbrSender"},
	} {
		congestion, err := quicparams.Parse("test", testCase.options)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		tlsConfig, err := tls.NewClient(ctx, log.NewNOPFactory().Logger(), "localhost", option.OutboundTLSOptions{
			Enabled: true, ServerName: "localhost", Insecure: true, ALPN: []string{"h3"},
		})
		if err != nil {
			t.Fatal(err)
		}
		client, err := newHTTP3ClientUT(ClientOptions{
			RawDialer: N.SystemDialer,
			TLSConfig: tlsConfig,
			Server:    M.SocksaddrFromNet(listener.Addr().(*net.UDPAddr)),
			HTTP3UT:   HTTP3UTOptions{Congestion: congestion},
		}, "", new(atomic.Bool))
		if err != nil {
			t.Fatal(err)
		}
		conn, err := client.(*http3ClientImpl).acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got := installedCongestion(t, conn.quicConn); got != testCase.want {
			t.Errorf("%s: installed %s, want %s", testCase.options.Congestion, got, testCase.want)
		}
		conn.quicConn.CloseWithError(0, "")
	}
}
