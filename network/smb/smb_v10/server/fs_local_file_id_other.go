//go:build !unix && !windows

package server

import "os"

func (fs *LocalFileSystem) fileID(_ string, _ os.FileInfo, _ *os.File) uint64 {
	return 0
}
