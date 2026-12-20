//go:build !unix && !windows

package hachimi

import (
	"syscall"
	"testing"
)

func socketBufferSizes(*testing.T, syscall.RawConn) [2]int { return [2]int{-1, -1} }
