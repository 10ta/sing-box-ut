//go:build unix

package hachimi

import (
	"syscall"
	"testing"
)

// socketBufferSizes returns the receive and send buffer sizes, -1 if unknown.
func socketBufferSizes(t *testing.T, raw syscall.RawConn) [2]int {
	t.Helper()
	sizes := [2]int{-1, -1}
	err := raw.Control(func(fd uintptr) {
		for i, option := range []int{syscall.SO_RCVBUF, syscall.SO_SNDBUF} {
			if size, err := syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, option); err == nil {
				sizes[i] = size
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return sizes
}
