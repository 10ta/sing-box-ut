package hachimi

import (
	"context"
	"errors"

	"github.com/sagernet/quic-go"
	qtls "github.com/sagernet/sing-quic"
)

// How a TCP stream ends. FIN says that everything was sent. A download whose
// target broke off ends with a reset instead, so that the client does not take
// it for complete; the router asks for it (route/interrupt_ut.go).
//
// A plain reset would also discard what is still on its way, and targets often
// reset a connection after a complete response. RESET_STREAM_AT
// (draft-ietf-quic-reliable-stream-reset) delivers what was written first. It
// is negotiated in the handshake, only with Meow (configureMeow): without it
// the parameter would tell us from hysteria2. A client in Chrome mode does not
// offer it either. Then the stream ends with FIN, as in hysteria2.

// InterruptWrite ends the download with an error once the client has read what
// was written before. It must not run at the same time as Write.
func (c *serverConn) InterruptWrite() {
	if !c.quicConn.ConnectionState().SupportsStreamResetPartialDelivery.Remote {
		c.evidence.ended("interrupted_as_eof")
		return // Close sends FIN
	}
	c.evidence.ended("interrupted")
	c.interrupted.Store(true)
	c.Stream.SetReliableBoundary()
	c.Stream.CancelWrite(0)
}

// interruptedError is the end of a download that the server has interrupted.
type interruptedError struct {
	err error
}

func (e *interruptedError) Error() string      { return "download interrupted: " + e.err.Error() }
func (e *interruptedError) Unwrap() error      { return e.err }
func (e *interruptedError) StreamInterrupted() {}

func wrapDownloadError(err error) error {
	var streamErr *quic.StreamError
	if errors.As(err, &streamErr) && streamErr.Remote {
		return &interruptedError{qtls.WrapError(err)}
	}
	return qtls.WrapError(err)
}

// CloseWrite ends the upload and leaves the download open: an application may
// close its half after the request and still wait for the response.
func (c *clientConn) CloseWrite() error {
	if !c.requestWritten.Load() {
		if _, err := c.Write(nil); err != nil {
			return err
		}
	}
	return qtls.WrapError(c.Stream.Close())
}

// After one direction has ended, a relay asks its source to tell when nothing
// is left of the connection (N.NotifyClose), and gives up the other direction
// then.

// NotifyClose of the server: a client that has ended its upload may still wait
// for the download. It is gone when it stops that, or with the connection.
func (c *serverConn) NotifyClose(callback func()) {
	context.AfterFunc(c.Stream.Context(), callback)
}

// NotifyClose of the client: a server that has ended the download reads no
// more of the upload.
func (c *clientConn) NotifyClose(callback func()) {
	callback()
}
