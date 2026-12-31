//go:build with_utls

package tls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"net"
	"testing"
	"time"

	utls "github.com/metacubex/utls"
)

// Without SNI the name must still be checked: a config made from a uTLS one
// (XHTTP over HTTP/3) accepts the server it names and no other.
func TestSTDConfigWithoutSNI(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"named.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(certificate)
	for name, want := range map[string]bool{"named.test": true, "other.test": false, "": false} {
		client := &UTLSClientConfig{config: &utls.Config{RootCAs: roots}, serverName: name, disableSNI: true, verifyServerName: true}
		config, err := client.lxSTDConfig()
		if err != nil {
			t.Fatal(err)
		}
		near, far := net.Pipe()
		sent := make(chan string, 1)
		go func() {
			server := tls.Server(far, &tls.Config{GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
				sent <- hello.ServerName
				return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
			}})
			_ = server.Handshake()
			far.Close()
		}()
		_ = near.SetDeadline(time.Now().Add(10 * time.Second))
		err = tls.Client(near, config).Handshake()
		near.Close()
		if (err == nil) != want {
			t.Errorf("server name %q: %v, want accepted: %v", name, err, want)
		}
		if sni := <-sent; sni != "" {
			t.Errorf("sent the name %q", sni)
		}
	}
}
