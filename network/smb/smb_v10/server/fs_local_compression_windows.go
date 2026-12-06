package server

import (
	"sync/atomic"
	"unsafe"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/informationlevels"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/types"
	"golang.org/x/sys/windows"
)

// FileCompressionInformation obtains FILE_COMPRESSION_INFO from the backing
// file or directory. The first field keeps the native buffer aligned on 386.
func (fs *LocalFileSystem) FileCompressionInformation(path string, file File) (informationlevels.SMB_QUERY_FILE_COMRESSION_INFO, error) {
	var native struct {
		compressedSize atomic.Uint64
		format         uint16
		unitShift      uint8
		chunkShift     uint8
		clusterShift   uint8
		reserved       [3]byte
	}
	err := fs.queryFileInformationByHandle(path, file, windows.FileCompressionInfo,
		(*byte)(unsafe.Pointer(&native)), uint32(unsafe.Sizeof(native)))
	if err != nil {
		return informationlevels.SMB_QUERY_FILE_COMRESSION_INFO{}, err
	}
	return informationlevels.SMB_QUERY_FILE_COMRESSION_INFO{
		Compressedfilesize:   types.LARGE_INTEGER{QuadPart: native.compressedSize.Load()},
		Compressionformat:    types.USHORT(native.format),
		Compressionunitshift: types.UCHAR(native.unitShift),
		Chunkshift:           types.UCHAR(native.chunkShift),
		Clustershift:         types.UCHAR(native.clusterShift),
	}, nil
}
