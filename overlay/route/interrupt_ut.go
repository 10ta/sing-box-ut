package route

import (
	"context"
	"errors"
	"io"
	"net"
	"time"

	"github.com/sagernet/sing/common"
	E "github.com/sagernet/sing/common/exceptions"
)

// A relay ends both connections with Close, whether a direction is complete or
// broke off, and Close looks like a proper end to whoever reads. For responses
// that end with their connection that makes half a file a whole one.
//
// So an error of the download is passed on: by a tunnel to its other end
// (writeInterrupter), and from there to the application, as a reset. Only
// tunnels that tell the two ends apart take part; nothing changes for others.

// writeInterrupter is a connection that can end what it sends with an error.
// What was written before still arrives.
type writeInterrupter interface {
	InterruptWrite()
}

// streamInterrupted is the error of reading from a tunnel whose other end has
// interrupted what it sends.
type streamInterrupted interface {
	error
	StreamInterrupted()
}

// A reset can discard what an application has received but not read yet, so it
// gets this long to read.
const interruptDelay = time.Second

// interruptUT is called with the error that ended a copy to destination,
// before destination is closed.
func interruptUT(destination net.Conn, err error) {
	if err == nil {
		return
	}
	var remote streamInterrupted
	isRemote := errors.As(err, &remote)
	if !isRemote && E.IsMulti(err, net.ErrClosed, io.ErrClosedPipe, context.Canceled) {
		return // this end closed the source, for reasons of its own
	}
	if conn, loaded := common.Cast[writeInterrupter](destination); loaded {
		conn.InterruptWrite()
		return
	}
	if !isRemote {
		return
	}
	if conn, loaded := common.Cast[interface{ SetLinger(sec int) error }](destination); loaded {
		time.Sleep(interruptDelay)
		_ = conn.SetLinger(0)
	}
}
