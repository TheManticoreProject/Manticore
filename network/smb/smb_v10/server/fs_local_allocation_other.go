//go:build !linux

package server

import "os"

// The portable metadata lacks physical allocation. Treat the file as dense.
func localAllocatedBytes(info os.FileInfo) int64 {
	return info.Size()
}
