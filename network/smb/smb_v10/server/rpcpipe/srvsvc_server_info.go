package rpcpipe

import (
	"context"
	"encoding/binary"

	"github.com/TheManticoreProject/Manticore/logger"
	srvsvc "github.com/TheManticoreProject/Manticore/network/dcerpc/interfaces/4b324fc8-1670-01d3-1278-5a47bf6ee188/3.0"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/ndr"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/rpcserver"
	"github.com/TheManticoreProject/Manticore/windows/errors/win32"
	mssrvs "github.com/TheManticoreProject/Manticore/windows/protocols/ms-srvs"
)

type netrServerGetInfoRequest struct {
	// Keep the UTF-16 terminator for validation of an optional server name.
	ServerName *[]uint16 `ndr:"unique,varying"`
	Level      ndr.DWORD
}

type netrServerGetInfoResponse struct {
	InfoStruct mssrvs.SERVER_INFO
	Status     ndr.DWORD `ndr:"retval"`
}

// netrServerGetInfo answers opnum 21's basic information levels (MS-SRVS 3.1.4.17).
func (s *srvsvcService) netrServerGetInfo(ctx context.Context, stub []byte) ([]byte, error) {
	// This NDR32 parameter is a top-level unique string. A non-null referent
	// immediately precedes its maximum, offset, and actual element counts.
	// The slice decoder preserves only the actual elements, so check the other
	// counts before decoding ([MS-RPCE] 3.1.1.5.3.2.1.7 and 3.1.1.5.3.2.1.12).
	if len(stub) >= 4 && binary.LittleEndian.Uint32(stub[:4]) != 0 {
		if len(stub) < 16 || binary.LittleEndian.Uint32(stub[8:12]) != 0 ||
			binary.LittleEndian.Uint32(stub[12:16]) > binary.LittleEndian.Uint32(stub[4:8]) {
			return nil, rpcserver.ErrBadStub
		}
	}

	var request netrServerGetInfoRequest
	if err := ndr.Unmarshal(stub, &request); err != nil {
		logger.Debugf("rpcpipe: srvsvc NetrServerGetInfo stub would not decode: %v", err)
		return nil, rpcserver.ErrBadStub
	}

	response := netrServerGetInfoResponse{InfoStruct: mssrvs.SERVER_INFO{Tag: request.Level}}
	name := s.serverName
	if request.ServerName != nil {
		// The name must be shorter than 1,024 UTF-16 code units, excluding the terminator.
		units := *request.ServerName
		valid := len(units) <= 1024
		if valid {
			name, valid = decodeSrvsvcWideString(units)
		}
		if !valid {
			response.Status = ndr.DWORD(win32.ERROR_INVALID_PARAMETER)
			return ndr.Marshal(&response)
		}
	}

	// SV_TYPE_SERVER means that the computer provides SMB server services.
	const serverTypeFileServer = 0x00000002
	switch request.Level {
	case 100:
		response.InfoStruct.ServerInfo100 = &mssrvs.SERVER_INFO_100{
			Sv100PlatformId: platformIDNT,
			Sv100Name:       ndr.WSTR(name),
		}
	case 101:
		response.InfoStruct.ServerInfo101 = &mssrvs.SERVER_INFO_101{
			Sv101PlatformId:   platformIDNT,
			Sv101Name:         ndr.WSTR(name),
			Sv101VersionMajor: ndr.DWORD(s.versionMajor),
			Sv101VersionMinor: ndr.DWORD(s.versionMinor),
			Sv101Type:         serverTypeFileServer,
			Sv101Comment:      ndr.WSTR(s.serverComment),
		}
	case 102:
		if s.serverInfo102 == nil || !s.authorized(ctx, srvsvc.OpnumNetrServerGetInfo, request.Level) {
			response.Status = ndr.DWORD(win32.ERROR_ACCESS_DENIED)
			break
		}
		info := *s.serverInfo102
		info.Sv102PlatformId = platformIDNT
		info.Sv102Name = ndr.WSTR(name)
		info.Sv102VersionMajor = ndr.DWORD(s.versionMajor)
		info.Sv102VersionMinor = ndr.DWORD(s.versionMinor)
		info.Sv102Type = serverTypeFileServer
		info.Sv102Comment = ndr.WSTR(s.serverComment)
		info.Sv102Licenses = 0
		response.InfoStruct.ServerInfo102 = &info
	default:
		response.Status = ndr.DWORD(win32.ERROR_INVALID_LEVEL)
	}

	return ndr.Marshal(&response)
}
