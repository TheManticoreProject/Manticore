package server

import (
	"math"
	"os"
	"syscall"
)

func localAllocatedBytes(info os.FileInfo) int64 {
	if info.Mode().IsRegular() {
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Blocks >= 0 {
			// Linux st_blocks measures allocations in 512-byte units.
			const blockBytes = 512
			if stat.Blocks > math.MaxInt64/blockBytes {
				return math.MaxInt64
			}
			return stat.Blocks * blockBytes
		}
	}
	return info.Size()
}
