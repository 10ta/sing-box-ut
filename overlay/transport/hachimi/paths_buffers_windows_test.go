package hachimi

import (
	"syscall"
	"testing"
	"unsafe"
)

// socketBufferSizes returns the receive and send buffer sizes, -1 if unknown.
func socketBufferSizes(t *testing.T, raw syscall.RawConn) [2]int {
	t.Helper()
	sizes := [2]int{-1, -1}
	err := raw.Control(func(fd uintptr) {
		for i, option := range []int32{syscall.SO_RCVBUF, syscall.SO_SNDBUF} {
			var size int32
			length := int32(unsafe.Sizeof(size))
			if syscall.Getsockopt(syscall.Handle(fd), syscall.SOL_SOCKET, option, (*byte)(unsafe.Pointer(&size)), &length) == nil {
				sizes[i] = int(size)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return sizes
}
