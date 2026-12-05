//go:build !unix && !windows

package server

import "os"

func (fs *LocalFileSystem) fileIdentity(_ string, _ os.FileInfo, _ *os.File) (fileID, volumeID uint64) {
	return 0, 0
}
