//go:build linux

package libbox

// The dial option "mambo" on Android. The app may not send TCP segments of its
// own; its root process may, which runs this library too and which the app
// starts for auto-redirect. mambo goes through the same door, so the app needs
// no change: the options carry a key auto-redirect does not know, the socket
// for its verdicts joins the two processes, and that for its listener is the
// UDP socket that knows the way out. The VPN protects that one, and the root
// process copies its mark.

import (
	"net"
	"net/netip"
	"syscall"
	"time"

	"github.com/sagernet/sing-box/common/mambo"
	"github.com/sagernet/sing/common/control"
	E "github.com/sagernet/sing/common/exceptions"
	"github.com/sagernet/sing/common/json"

	"golang.org/x/sys/unix"
)

type mamboOptions struct {
	Mambo *mamboRequest `json:"ut_mambo,omitempty"`
}

type mamboRequest struct {
	Local  netip.Addr     `json:"local"`
	Remote netip.AddrPort `json:"remote"`
	MTU    int            `json:"mtu"`
}

// DialMambo opens the connection in the root process.
func (w *platformInterfaceWrapper) DialMambo(options mambo.Options) (net.Conn, error) {
	content, err := json.Marshal(mamboOptions{&mamboRequest{options.Local, options.Remote, options.MTU}})
	if err != nil {
		return nil, err
	}
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, E.Cause(err, "mambo: create socketpair")
	}
	defer unix.Close(pair[1])
	pipe, err := connFromFileDescriptor(pair[0], "mambo")
	if err != nil {
		return nil, E.Cause(err, "mambo: open socketpair")
	}
	var session AutoRedirectSession
	err = control.Raw(options.Route, func(route uintptr) (err error) {
		session, err = w.iif.CreateAutoRedirect(content, &autoRedirectHandlerWrapper{
			judgeFlowFD: pair[1],
			listenerFileDescriptor: func() (int, error) {
				return unix.FcntlInt(route, unix.F_DUPFD_CLOEXEC, 0)
			},
			logger: options.Logger,
		})
		return
	})
	if err != nil {
		_ = pipe.Close()
		return nil, E.Cause(err, "mambo: root process")
	}
	// A call into the other process: the user of the connection does not wait for it.
	return mambo.NewRelayConn(pipe, options.Remote, func() { go session.Close() })
}

// newMamboService is the root process's side. It returns nil if the options
// are those of auto-redirect.
func newMamboService(content []byte, handler AutoRedirectHandler) (AutoRedirectSession, error) {
	var options mamboOptions
	if json.Unmarshal(content, &options) != nil || options.Mambo == nil {
		return nil, nil
	}
	routeFD, err := handler.RedirectListenerFileDescriptor()
	if err != nil {
		return nil, E.Cause(err, "get route socket")
	}
	route, err := connFromFileDescriptor(int(routeFD), "mambo-route")
	if err != nil {
		return nil, E.Cause(err, "open route socket")
	}
	defer route.Close()
	syscallConn, isSyscallConn := route.(syscall.Conn)
	if !isSyscallConn {
		return nil, E.New("no access to the route socket")
	}
	rawConn, err := syscallConn.SyscallConn()
	if err != nil {
		return nil, err
	}
	pipeFD, err := handler.JudgeFlowFileDescriptor()
	if err != nil {
		return nil, E.Cause(err, "get socketpair")
	}
	pipe, err := connFromFileDescriptor(int(pipeFD), "mambo")
	if err != nil {
		return nil, E.Cause(err, "open socketpair")
	}
	conn, err := mambo.Dial(mambo.Options{
		Logger: &autoRedirectServiceLogger{handler},
		Route:  rawConn,
		Local:  options.Mambo.Local,
		Remote: options.Mambo.Remote,
		MTU:    options.Mambo.MTU,
	})
	if err != nil {
		_ = pipe.Close()
		return nil, err
	}
	served := make(chan struct{})
	go func() {
		mambo.Serve(conn, pipe)
		close(served)
	}()
	return &mamboSession{conn, served}, nil
}

type mamboSession struct {
	conn   *mambo.Conn
	served chan struct{}
}

// Close comes right after the app has closed its end of the pipe, which ends
// the connection by itself once the last datagrams are sent.
func (s *mamboSession) Close() error {
	select {
	case <-s.served:
	case <-time.After(mambo.RelayDrain):
	}
	return s.conn.Close()
}

func (s *mamboSession) UpdateRouteAddressSet() error {
	return nil
}
