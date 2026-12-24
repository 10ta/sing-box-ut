package backend

// Windows, through WinDivert 2.2.2: its driver hands over the packets that
// match a filter before the system's TCP stack sees them, and sends ours. The
// filter names both endpoints of one connection, so no other traffic is held
// up. A bound TCP socket that never listens reserves the port.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/10ta/sing-box-ut/tools/manbo/internal/mimic"
)

const (
	socketBuffer = 8 << 20

	// x64 files of WinDivert-2.2.2-A.zip
	divertDLL       = "WinDivert.dll"
	divertDLLSum    = "c1e060ee19444a259b2162f8af0f3fe8c4428a1c6f694dce20de194ac8d7d9a2"
	divertDriver    = "WinDivert64.sys"
	divertDriverSum = "8da085332782708d8767bcace5327a6ec7283c17cfb85e40b03cd2323a90ddc2"

	divertLayerNetwork = 0
	divertShutdownRecv = 1
	divertQueueLength  = 0
	divertQueueSize    = 2

	// struct WINDIVERT_ADDRESS
	divertAddressLen = 80
	divertOutbound   = 1 << 17
	divertIPv6       = 1 << 20
	divertIPSum      = 1 << 21
	divertTCPSum     = 1 << 22

	// IP_UNICAST_IF and IPV6_UNICAST_IF
	unicastInterface = 31
	// SO_EXCLUSIVEADDRUSE is ~SO_REUSEADDR
	exclusiveAddress = -5
)

type divertAPI struct {
	files                                       []windows.Handle // keeps the files from being replaced
	open, recv, send, shutdown, close, setParam *windows.Proc
}

type windowsBackend struct {
	options Options
	index   int
	family  int
	started time.Time
	api     *divertAPI
}

func New(options Options) (Backend, error) {
	b, err := newWindows(options)
	if err != nil {
		return nil, err
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		return nil, errors.New("WinDivert needs an administrator")
	}
	if b.api, err = loadDivert(options.WinDivertDir); err != nil {
		return nil, err
	}
	return b, nil
}

func newWindows(options Options) (*windowsBackend, error) {
	b := &windowsBackend{options: options, family: windows.AF_INET6, started: time.Now()}
	if options.Mark != 0 {
		return nil, errors.New("there are no routing marks on Windows")
	}
	if options.Remote.Addr().Is4() {
		b.family = windows.AF_INET
	}
	if options.Interface != "" {
		iface, err := net.InterfaceByName(options.Interface)
		if err != nil {
			return nil, err
		}
		b.index = iface.Index
	}
	var data windows.WSAData
	if err := windows.WSAStartup(0x202, &data); err != nil {
		return nil, err
	}
	return b, nil
}

// openVerified opens a file of a known hash in a way that nobody can write to
// it or replace it as long as the handle is open.
func openVerified(dir, name, want string) (windows.Handle, error) {
	path, err := windows.UTF16PtrFromString(filepath.Join(dir, name))
	if err != nil {
		return 0, err
	}
	handle, err := windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return 0, fmt.Errorf("%s in %s: %w", name, dir, err)
	}
	hash := sha256.New()
	buf := make([]byte, 64<<10)
	for {
		var n uint32
		if err = windows.ReadFile(handle, buf, &n, nil); err != nil && err != io.EOF {
			windows.CloseHandle(handle)
			return 0, err
		}
		if n == 0 {
			break
		}
		hash.Write(buf[:n])
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != want {
		windows.CloseHandle(handle)
		return 0, fmt.Errorf("%s in %s is not that of WinDivert 2.2.2 (SHA-256 %s)", name, dir, got)
	}
	return handle, nil
}

func divertDir(dir string) (string, error) {
	if dir == "" {
		executable, err := os.Executable()
		if err != nil {
			return "", err
		}
		dir = filepath.Dir(executable)
	}
	return filepath.Abs(dir)
}

func loadDivert(dir string) (*divertAPI, error) {
	dir, err := divertDir(dir)
	if err != nil {
		return nil, err
	}
	api := new(divertAPI)
	for _, file := range [][2]string{{divertDLL, divertDLLSum}, {divertDriver, divertDriverSum}} {
		handle, err := openVerified(dir, file[0], file[1])
		if err != nil {
			api.release()
			return nil, err
		}
		api.files = append(api.files, handle)
	}
	path := filepath.Join(dir, divertDLL)
	library, err := windows.LoadLibraryEx(path, 0, windows.LOAD_WITH_ALTERED_SEARCH_PATH)
	if err != nil {
		api.release()
		return nil, fmt.Errorf("load %s: %w", path, err)
	}
	dll := &windows.DLL{Name: path, Handle: library}
	for name, proc := range map[string]**windows.Proc{
		"WinDivertOpen":     &api.open,
		"WinDivertRecv":     &api.recv,
		"WinDivertSend":     &api.send,
		"WinDivertShutdown": &api.shutdown,
		"WinDivertClose":    &api.close,
		"WinDivertSetParam": &api.setParam,
	} {
		if *proc, err = dll.FindProc(name); err != nil {
			api.release()
			return nil, err
		}
	}
	return api, nil
}

func (a *divertAPI) release() {
	for _, handle := range a.files {
		windows.CloseHandle(handle)
	}
	a.files = nil
}

func (b *windowsBackend) Close() error {
	b.api.release()
	return nil
}

// Now relies on Go's monotonic clock, which on Windows includes sleep.
func (b *windowsBackend) Now() time.Duration { return time.Since(b.started) }

func (b *windowsBackend) Route() (netip.Addr, error) {
	fd, err := windows.Socket(b.family, windows.SOCK_DGRAM, 0)
	if err != nil {
		return netip.Addr{}, err
	}
	defer windows.Closesocket(fd)
	if b.index != 0 {
		if b.family == windows.AF_INET {
			// this one wants the index in network byte order
			err = windows.SetsockoptInt(fd, windows.IPPROTO_IP, unicastInterface, int(int32(bits.ReverseBytes32(uint32(b.index)))))
		} else {
			err = windows.SetsockoptInt(fd, windows.IPPROTO_IPV6, unicastInterface, b.index)
		}
		if err != nil {
			return netip.Addr{}, err
		}
	}
	if err = windows.Connect(fd, sockaddr(b.options.Remote)); err != nil {
		return netip.Addr{}, fmt.Errorf("no route to %v: %w", b.options.Remote.Addr(), err)
	}
	name, err := windows.Getsockname(fd)
	if err != nil {
		return netip.Addr{}, err
	}
	return addrPort(name).Addr(), nil
}

// interfaceOf finds the interface that has an address.
func interfaceOf(local netip.Addr) (*net.Interface, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	for _, iface := range interfaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			if prefix, err := netip.ParsePrefix(addr.String()); err == nil && prefix.Addr().Unmap() == local {
				return &iface, nil
			}
		}
	}
	return nil, fmt.Errorf("no interface has the address %v", local)
}

type windowsConn struct {
	api     *divertAPI
	flow    *mimic.Flow
	mtu     int
	hold    windows.Handle
	handle  uintptr
	id      uint16
	address [divertAddressLen]byte // of outgoing packets
	sent    uint32

	recvAddress [divertAddressLen]byte
	received    uint32
	closed      atomic.Bool
}

func (b *windowsBackend) Open() (_ Conn, err error) {
	local, err := b.Route()
	if err != nil {
		return nil, err
	}
	iface, err := interfaceOf(local)
	if err != nil {
		return nil, err
	}
	c := &windowsConn{api: b.api, mtu: iface.MTU, hold: windows.InvalidHandle, handle: uintptr(windows.InvalidHandle)}
	defer func() {
		if err != nil {
			c.Release()
		}
	}()
	if c.hold, err = windows.Socket(b.family, windows.SOCK_STREAM, 0); err != nil {
		return nil, err
	}
	if err = windows.SetsockoptInt(c.hold, windows.SOL_SOCKET, exclusiveAddress, 1); err != nil {
		return nil, err
	}
	if err = windows.Bind(c.hold, sockaddr(netip.AddrPortFrom(local, 0))); err != nil {
		return nil, fmt.Errorf("reserve a TCP port: %w", err)
	}
	name, err := windows.Getsockname(c.hold)
	if err != nil {
		return nil, err
	}
	if c.flow, err = mimic.NewFlow(addrPort(name), b.options.Remote); err != nil {
		return nil, err
	}

	filter, err := windows.BytePtrFromString(flowFilter(c.flow))
	if err != nil {
		return nil, err
	}
	handle, _, callErr := b.api.open.Call(uintptr(unsafe.Pointer(filter)), divertLayerNetwork, 0, 0)
	if handle == uintptr(windows.InvalidHandle) {
		return nil, fmt.Errorf("WinDivertOpen: %w", callErr)
	}
	c.handle = handle
	b.api.setParam.Call(handle, divertQueueLength, 16384)
	b.api.setParam.Call(handle, divertQueueSize, socketBuffer)

	flags := uint32(divertOutbound | divertIPSum | divertTCPSum)
	if b.family == windows.AF_INET6 {
		flags |= divertIPv6
	}
	binary.LittleEndian.PutUint32(c.address[8:], flags)
	binary.LittleEndian.PutUint32(c.address[16:], uint32(iface.Index))
	return c, nil
}

func flowFilter(flow *mimic.Flow) string {
	ip := "ip"
	if flow.Remote.Addr().Is6() {
		ip = "ipv6"
	}
	return fmt.Sprintf("inbound and tcp and %s.SrcAddr == %s and %s.DstAddr == %s and tcp.SrcPort == %d and tcp.DstPort == %d",
		ip, flow.Remote.Addr(), ip, flow.Local.Addr(), flow.Remote.Port(), flow.Local.Port())
}

func (c *windowsConn) Local() netip.AddrPort { return c.flow.Local }
func (c *windowsConn) MTU() int              { return c.mtu }

func (c *windowsConn) Send(frame []byte) error {
	c.id++
	packet := c.flow.PutIP(frame, c.id)
	if len(packet) > c.mtu {
		return ErrTooBig
	}
	ok, _, err := c.api.send.Call(c.handle, uintptr(unsafe.Pointer(&packet[0])), uintptr(len(packet)),
		uintptr(unsafe.Pointer(&c.sent)), uintptr(unsafe.Pointer(&c.address[0])))
	if ok == 0 {
		return fmt.Errorf("WinDivertSend: %w", err)
	}
	return nil
}

func (c *windowsConn) Recv(buf []byte) (Received, error) {
	ok, _, err := c.api.recv.Call(c.handle, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)),
		uintptr(unsafe.Pointer(&c.received)), uintptr(unsafe.Pointer(&c.recvAddress[0])))
	if ok == 0 {
		switch {
		case c.closed.Load():
			return Received{}, net.ErrClosed
		case err == windows.ERROR_INSUFFICIENT_BUFFER:
			return Received{}, mimic.ErrTruncated
		}
		return Received{}, fmt.Errorf("WinDivertRecv: %w", err)
	}
	tcp, err := c.flow.ParseIP(buf[:c.received])
	if err != nil {
		return Received{}, err
	}
	flags := binary.LittleEndian.Uint32(c.recvAddress[8:])
	return Received{TCP: tcp, Verified: flags&divertTCPSum != 0}, nil
}

func (c *windowsConn) Close() error {
	if c.handle == uintptr(windows.InvalidHandle) || c.closed.Swap(true) {
		return nil
	}
	if ok, _, err := c.api.shutdown.Call(c.handle, divertShutdownRecv); ok == 0 {
		return fmt.Errorf("WinDivertShutdown: %w", err)
	}
	return nil
}

func (c *windowsConn) Release() error {
	errs := []error{c.Close()}
	if c.handle != uintptr(windows.InvalidHandle) {
		if ok, _, err := c.api.close.Call(c.handle); ok == 0 {
			errs = append(errs, fmt.Errorf("WinDivertClose: %w", err))
		}
		c.handle = uintptr(windows.InvalidHandle)
	}
	if c.hold != windows.InvalidHandle {
		errs = append(errs, windows.Closesocket(c.hold))
		c.hold = windows.InvalidHandle
	}
	return errors.Join(errs...)
}

// Inspect reports what can be told without loading the driver: opening a
// WinDivert handle installs it, which is up to "manbo run".
func Inspect(options Options) []Check {
	b, err := newWindows(options)
	if err != nil {
		return []Check{{Name: "options", Err: err}}
	}
	var checks []Check
	local, err := b.Route()
	detail := fmt.Sprintf("from %v", local)
	if err == nil {
		if iface, ifaceErr := interfaceOf(local); ifaceErr == nil {
			detail = fmt.Sprintf("from %v on %s, MTU %d", local, iface.Name, iface.MTU)
		}
	}
	checks = append(checks, Check{Name: "route", Err: err, Detail: detail})
	if windows.GetCurrentProcessToken().IsElevated() {
		err = nil
	} else {
		err = errors.New("not running as administrator")
	}
	checks = append(checks, Check{Name: "administrator", Err: err, Detail: "yes"})
	dir, err := divertDir(options.WinDivertDir)
	for _, file := range [][2]string{{divertDLL, divertDLLSum}, {divertDriver, divertDriverSum}} {
		if err == nil {
			var handle windows.Handle
			if handle, err = openVerified(dir, file[0], file[1]); err == nil {
				windows.CloseHandle(handle)
			}
		}
		checks = append(checks, Check{Name: file[0], Err: err, Detail: "WinDivert 2.2.2, not loaded"})
	}
	return checks
}

// RaiseBuffers enlarges the buffers of the local UDP socket and returns the
// sizes the system granted.
func RaiseBuffers(conn *net.UDPConn) (read, write int) {
	_ = conn.SetReadBuffer(socketBuffer)
	_ = conn.SetWriteBuffer(socketBuffer)
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, 0
	}
	_ = raw.Control(func(fd uintptr) {
		read, _ = windows.GetsockoptInt(windows.Handle(fd), windows.SOL_SOCKET, windows.SO_RCVBUF)
		write, _ = windows.GetsockoptInt(windows.Handle(fd), windows.SOL_SOCKET, windows.SO_SNDBUF)
	})
	return read, write
}

func sockaddr(a netip.AddrPort) windows.Sockaddr {
	if a.Addr().Is4() {
		return &windows.SockaddrInet4{Port: int(a.Port()), Addr: a.Addr().As4()}
	}
	return &windows.SockaddrInet6{Port: int(a.Port()), Addr: a.Addr().As16()}
}

func addrPort(sa windows.Sockaddr) netip.AddrPort {
	switch sa := sa.(type) {
	case *windows.SockaddrInet4:
		return netip.AddrPortFrom(netip.AddrFrom4(sa.Addr), uint16(sa.Port))
	case *windows.SockaddrInet6:
		return netip.AddrPortFrom(netip.AddrFrom16(sa.Addr), uint16(sa.Port))
	}
	return netip.AddrPort{}
}
