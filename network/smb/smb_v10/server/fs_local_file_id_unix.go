//go:build unix

package server

import (
	"os"
	"syscall"
)

func (fs *LocalFileSystem) fileID(_ string, info os.FileInfo, _ *os.File) uint64 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(stat.Ino)
	}
	return 0
}
