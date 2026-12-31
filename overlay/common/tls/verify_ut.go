package tls

import (
	"crypto/tls"
	"crypto/x509"
	"time"
)

// verifyConnection checks the server's certificate against serverName, for a
// client that sends no SNI. The copied utls_client_std_lx.go calls it;
// upstream's own is gone since 1.15.0-beta.8, which checks the same in
// VerifyPeerCertificate. Unlike that, this one also runs when a session is
// resumed.
func verifyConnection(rootCAs *x509.CertPool, timeFunc func() time.Time, serverName string) func(state tls.ConnectionState) error {
	return func(state tls.ConnectionState) error {
		if serverName == "" {
			return errMissingServerName
		}
		return verifySystemTLSPeer(rootCAs, serverName, timeFunc, state.PeerCertificates)
	}
}
