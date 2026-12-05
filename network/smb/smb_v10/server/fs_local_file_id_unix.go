//go:build unix

package server

import (
	"os"
	"syscall"
)

func (fs *LocalFileSystem) fileIdentity(_ string, info os.FileInfo, _ *os.File) (fileID, volumeID uint64) {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(stat.Ino), uint64(stat.Dev)
	}
	return 0, 0
}
