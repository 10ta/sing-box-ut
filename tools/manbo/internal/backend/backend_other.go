//go:build !linux && !(windows && amd64)

package backend

// Windows on ARM64 ends up here: WinDivert 2.2.2 has no signed ARM64 driver.

import "net"

func New(Options) (Backend, error) { return nil, ErrUnsupported }

func Inspect(Options) []Check { return []Check{{Name: "platform", Err: ErrUnsupported}} }

func RaiseBuffers(*net.UDPConn) (read, write int) { return 0, 0 }
