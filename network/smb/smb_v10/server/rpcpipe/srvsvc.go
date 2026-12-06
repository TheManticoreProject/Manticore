package rpcpipe

import (
	"bytes"
	"context"
	"math"
	"strings"
	"unicode"
	"unicode/utf16"

	aclrevision "github.com/TheManticoreProject/winacl/acl/revision"
	"github.com/TheManticoreProject/winacl/securitydescriptor"
	sdcontrol "github.com/TheManticoreProject/winacl/securitydescriptor/control"

	"github.com/TheManticoreProject/Manticore/logger"
	srvsvc "github.com/TheManticoreProject/Manticore/network/dcerpc/interfaces/4b324fc8-1670-01d3-1278-5a47bf6ee188/3.0"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/ndr"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/syntax"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/rpcserver"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/server"
	"github.com/TheManticoreProject/Manticore/windows/errors/win32"
	mssrvs "github.com/TheManticoreProject/Manticore/windows/protocols/ms-srvs"
)

// srvsvcService answers the srvsvc interface ([MS-SRVS]).
//
// It serves basic server information, share enumeration and lookup. Unimplemented methods fault
// with nca_s_op_rng_error.
type srvsvcService struct {
	// shares supplies the shares to report, called afresh for each request.
	shares       func() []ShareEntry
	shareDetails func(name string) mssrvs.SHARE_INFO_502_I

	serverName    string
	serverComment string
	versionMajor  uint32
	versionMinor  uint32
	authorize     func(domain, username string, opnum uint16, level uint32) bool
	serverInfo102 *mssrvs.SERVER_INFO_102
}

// netrShareEnumRequest is the [in] parameter set of NetrShareEnum.
//
// It mirrors the client-side declaration in the interface's functions package,
// which is unexported there. The NDR tags are what matter and they are identical:
// the two have to agree on the wire or nothing decodes.
type netrShareEnumRequest struct {
	ServerName            *ndr.WSTR `ndr:"unique"`
	InfoStruct            mssrvs.SHARE_ENUM_STRUCT
	PreferedMaximumLength ndr.DWORD
	ResumeHandle          *ndr.DWORD `ndr:"unique"`
}

// netrShareEnumResponse is the [out] parameter set and return value of
// NetrShareEnum.
type netrShareEnumResponse struct {
	InfoStruct   mssrvs.SHARE_ENUM_STRUCT
	TotalEntries ndr.DWORD
	ResumeHandle *ndr.DWORD `ndr:"unique"`
	Status       ndr.DWORD  `ndr:"retval"`
}

// maxPreferredLength is MAX_PREFERRED_LENGTH, the value a client sends to mean
// "no limit, send everything" ([MS-SRVS] 2.2.2.1). It is what every ordinary
// share listing sends.
const maxPreferredLength = 0xFFFFFFFF

// Non-clustered enumeration and lookup clear the three cluster type bits.
const clusterShareTypes = 0x0E000000

// AbstractSyntax identifies the srvsvc interface, version 3.0.
func (s *srvsvcService) AbstractSyntax() syntax.SyntaxID {
	return srvsvc.SyntaxID()
}

// Call runs one srvsvc method.
func (s *srvsvcService) Call(opnum uint16, stub []byte) ([]byte, error) {
	return s.CallContext(context.Background(), opnum, stub)
}

func (s *srvsvcService) CallContext(ctx context.Context, opnum uint16, stub []byte) ([]byte, error) {
	switch opnum {
	case srvsvc.OpnumNetrShareEnum:
		return s.netrShareEnum(ctx, stub)
	case srvsvc.OpnumNetrShareGetInfo:
		return s.netrShareGetInfo(stub)
	case srvsvc.OpnumNetrServerGetInfo:
		return s.netrServerGetInfo(ctx, stub)
	default:
		return nil, rpcserver.ErrUnknownOpnum
	}
}

func (s *srvsvcService) authorized(ctx context.Context, opnum uint16, level ndr.DWORD) bool {
	identity, ok := ctx.Value(pipeIdentityKey{}).(server.PipeIdentity)
	return ok && identity.Username != "" && s.authorize != nil &&
		s.authorize(identity.Domain, identity.Username, opnum, uint32(level))
}

type netrShareGetInfoRequest struct {
	ServerName *ndr.WSTR `ndr:"unique"`
	// Preserve the UTF-16 terminator so an unterminated name can receive
	// ERROR_INVALID_PARAMETER as required by MS-SRVS.
	NetName []uint16 `ndr:"inline,varying"`
	Level   ndr.DWORD
}

type netrShareGetInfoResponse struct {
	InfoStruct mssrvs.SHARE_INFO
	Status     ndr.DWORD `ndr:"retval"`
}

// netrShareGetInfo returns the configured metadata supported by the share
// enumeration (MS-SRVS 3.1.4.10).
func (s *srvsvcService) netrShareGetInfo(stub []byte) ([]byte, error) {
	var request netrShareGetInfoRequest
	if err := ndr.Unmarshal(stub, &request); err != nil {
		logger.Debugf("rpcpipe: srvsvc NetrShareGetInfo stub would not decode: %v", err)
		return nil, rpcserver.ErrBadStub
	}

	response := netrShareGetInfoResponse{InfoStruct: mssrvs.SHARE_INFO{Tag: request.Level}}
	name, valid := decodeSrvsvcWideString(request.NetName)
	if !valid || name == "" {
		response.Status = ndr.DWORD(win32.ERROR_INVALID_PARAMETER)
		return ndr.Marshal(&response)
	}
	if request.Level != 0 && request.Level != 1 {
		response.Status = ndr.DWORD(win32.ERROR_INVALID_LEVEL)
		return ndr.Marshal(&response)
	}

	// The handler serves a single share namespace, so optional server aliases
	// resolve to the same configured shares. Match Server.Share's uppercase keys.
	nameKey := strings.ToUpper(name)
	for _, entry := range s.shares() {
		if strings.ToUpper(entry.Name) != nameKey {
			continue
		}
		if request.Level == 0 {
			response.InfoStruct.ShareInfo0 = &mssrvs.SHARE_INFO_0{Shi0Netname: ndr.WSTR(entry.Name)}
		} else {
			// MS-SRVS 3.1.4.10 clears the FS, SOFS and DFS cluster type bits.
			response.InfoStruct.ShareInfo1 = &mssrvs.SHARE_INFO_1{
				Shi1Netname: ndr.WSTR(entry.Name),
				Shi1Type:    ndr.DWORD(entry.Type &^ clusterShareTypes),
				Shi1Remark:  ndr.WSTR(entry.Comment),
			}
		}
		return ndr.Marshal(&response)
	}
	response.Status = ndr.DWORD(win32.NERR_NetNameNotFound)
	return ndr.Marshal(&response)
}

// decodeSrvsvcWideString accepts well-formed UTF-16 ending in one terminator.
func decodeSrvsvcWideString(units []uint16) (string, bool) {
	end := len(units) - 1
	if end < 0 || units[end] != 0 {
		return "", false
	}
	var name strings.Builder
	for i := 0; i < end; i++ {
		char := rune(units[i])
		if char == 0 {
			return "", false
		}
		if utf16.IsSurrogate(char) {
			i++
			if i == end {
				return "", false
			}
			char = utf16.DecodeRune(char, rune(units[i]))
			if char == unicode.ReplacementChar {
				return "", false
			}
		}
		name.WriteRune(char)
	}
	return name.String(), true
}

// netrShareEnum answers NetrShareEnum, opnum 15 ([MS-SRVS] 3.1.4.8).
//
// Levels 0 and 1 are always available. Privileged levels 2 and 502 require an
// explicit details source and authorization from the verified SMB caller.
func (s *srvsvcService) netrShareEnum(ctx context.Context, stub []byte) ([]byte, error) {
	var request netrShareEnumRequest
	if err := ndr.Unmarshal(stub, &request); err != nil {
		logger.Debugf("rpcpipe: srvsvc NetrShareEnum stub would not decode: %v", err)
		return nil, rpcserver.ErrBadStub
	}

	level := uint32(request.InfoStruct.Level)
	extended := level == 2 || level == 502
	response := &netrShareEnumResponse{
		InfoStruct: mssrvs.SHARE_ENUM_STRUCT{
			Level:     ndr.DWORD(level),
			ShareInfo: mssrvs.SHARE_ENUM_UNION{Tag: ndr.DWORD(level)},
		},
		ResumeHandle: echoResumeHandle(request.ResumeHandle, 0),
	}
	if level != 0 && level != 1 && (!extended || s.shareDetails == nil) {
		logger.Debugf("rpcpipe: srvsvc NetrShareEnum asked for level %d, which is not served", level)
		response.Status = ndr.DWORD(win32.ERROR_INVALID_LEVEL)
		return ndr.Marshal(response)
	}
	if extended && !s.authorized(ctx, srvsvc.OpnumNetrShareEnum, request.InfoStruct.Level) {
		response.Status = ndr.DWORD(win32.ERROR_ACCESS_DENIED)
		return ndr.Marshal(response)
	}

	// A resume handle past the end is not an error: the enumeration has simply
	// finished, and answering an empty list is how a client learns that.
	all := s.shares()
	from := 0
	if request.ResumeHandle != nil {
		from = int(uint32(*request.ResumeHandle))
	}
	if from < 0 || from > len(all) {
		from = len(all)
	}
	remaining := all[from:]
	var details map[string]mssrvs.SHARE_INFO_502_I
	if extended {
		details = make(map[string]mssrvs.SHARE_INFO_502_I, len(remaining))
		for _, entry := range remaining {
			info := s.shareDetails(entry.Name)
			if level == 502 && len(info.Shi502SecurityDescriptor) != 0 {
				descriptor := info.Shi502SecurityDescriptor
				if !validShareSecurityDescriptor(descriptor) {
					logger.Debugf("rpcpipe: srvsvc NetrShareEnum share %q has an invalid security descriptor", entry.Name)
					response.Status = ndr.DWORD(win32.ERROR_INVALID_SECURITY_DESCR)
					return ndr.Marshal(response)
				}
				info.Shi502SecurityDescriptor = bytes.Clone(descriptor)
			} else {
				info.Shi502SecurityDescriptor = nil
			}
			details[entry.Name] = info
		}
	}

	// The client's budget is a preference, not a limit on the wire: it asks for
	// an answer of about that size and takes a resume handle for the rest.
	// MAX_PREFERRED_LENGTH waives it, which is what an ordinary listing sends.
	sent := remaining
	truncated := false
	if budget := uint32(request.PreferedMaximumLength); budget != maxPreferredLength {
		sent, truncated = fitEntries(remaining, level, budget, details)
	}
	if truncated && len(sent) == 0 {
		response.Status = ndr.DWORD(win32.NERR_BufTooSmall)
		return ndr.Marshal(response)
	}

	response.InfoStruct = shareEnumStruct(level, sent, details)
	response.TotalEntries = ndr.DWORD(len(remaining))
	if truncated {
		// ERROR_MORE_DATA with a resume handle is how the enumeration continues.
		// The handle is an index into the share list, so a share added or removed
		// between two calls shifts what a resumed enumeration sees; SMB offers no
		// way to hold an enumeration open across calls, so an index is the whole
		// of what a resume handle can be.
		response.Status = ndr.DWORD(win32.ERROR_MORE_DATA)
		response.ResumeHandle = echoResumeHandle(request.ResumeHandle, uint32(from+len(sent)))
	}

	logger.Debugf("rpcpipe: srvsvc NetrShareEnum level %d reported %d of %d shares from %d",
		level, len(sent), len(remaining), from)
	return ndr.Marshal(response)
}

func validShareSecurityDescriptor(descriptor []byte) bool {
	if uint64(len(descriptor)) > math.MaxUint32 {
		return false
	}
	var parsed securitydescriptor.NtSecurityDescriptor
	if _, err := parsed.Unmarshal(descriptor); err != nil || parsed.Header.Revision != 1 {
		return false
	}
	control := parsed.Header.Control.RawValue
	// MS-DTYP 2.4.6 requires the corresponding presence bit for each
	// nonzero ACL offset. Zero offsets are allowed for null ACLs.
	if control&sdcontrol.NT_SECURITY_DESCRIPTOR_CONTROL_SR == 0 ||
		(parsed.DACL != nil && control&sdcontrol.NT_SECURITY_DESCRIPTOR_CONTROL_DP == 0) ||
		(parsed.SACL != nil && control&sdcontrol.NT_SECURITY_DESCRIPTOR_CONTROL_SP == 0) {
		return false
	}
	// MS-DTYP 2.4.2.2 specifies revision 1 for the owner and group SIDs.
	if (parsed.Owner != nil && parsed.Owner.SID.RevisionLevel != 1) ||
		(parsed.Group != nil && parsed.Group.SID.RevisionLevel != 1) {
		return false
	}
	// MS-DTYP 2.4.5 permits only ACL_REVISION or ACL_REVISION_DS on the wire.
	return (parsed.DACL == nil || validShareACLRevision(parsed.DACL.Header.Revision.Value)) &&
		(parsed.SACL == nil || validShareACLRevision(parsed.SACL.Header.Revision.Value))
}

func validShareACLRevision(revision byte) bool {
	return revision == aclrevision.ACL_REVISION || revision == aclrevision.ACL_REVISION_DS
}

// shareEnumStruct builds the level's container around a set of entries.
func shareEnumStruct(level uint32, entries []ShareEntry, details map[string]mssrvs.SHARE_INFO_502_I) mssrvs.SHARE_ENUM_STRUCT {
	info := mssrvs.SHARE_ENUM_UNION{Tag: ndr.DWORD(level)}

	switch level {
	case 0:
		buffer := make([]mssrvs.SHARE_INFO_0, 0, len(entries))
		for _, entry := range entries {
			buffer = append(buffer, mssrvs.SHARE_INFO_0{Shi0Netname: ndr.WSTR(entry.Name)})
		}
		info.Level0 = &mssrvs.SHARE_INFO_0_CONTAINER{
			EntriesRead: ndr.DWORD(len(buffer)),
			Buffer:      buffer,
		}
	case 1:
		buffer := make([]mssrvs.SHARE_INFO_1, 0, len(entries))
		for _, entry := range entries {
			buffer = append(buffer, mssrvs.SHARE_INFO_1{
				Shi1Netname: ndr.WSTR(entry.Name),
				Shi1Type:    ndr.DWORD(entry.Type),
				Shi1Remark:  ndr.WSTR(entry.Comment),
			})
		}
		info.Level1 = &mssrvs.SHARE_INFO_1_CONTAINER{
			EntriesRead: ndr.DWORD(len(buffer)),
			Buffer:      buffer,
		}
	case 2:
		buffer := make([]mssrvs.SHARE_INFO_2, 0, len(entries))
		for _, entry := range entries {
			detail := details[entry.Name]
			buffer = append(buffer, mssrvs.SHARE_INFO_2{
				Shi2Netname:     ndr.WSTR(entry.Name),
				Shi2Type:        ndr.DWORD(entry.Type &^ clusterShareTypes),
				Shi2Remark:      ndr.WSTR(entry.Comment),
				Shi2MaxUses:     detail.Shi502MaxUses,
				Shi2CurrentUses: detail.Shi502CurrentUses,
				Shi2Path:        detail.Shi502Path,
			})
		}
		info.Level2 = &mssrvs.SHARE_INFO_2_CONTAINER{EntriesRead: ndr.DWORD(len(buffer)), Buffer: buffer}
	case 502:
		buffer := make([]mssrvs.SHARE_INFO_502_I, 0, len(entries))
		for _, entry := range entries {
			detail := details[entry.Name]
			buffer = append(buffer, mssrvs.SHARE_INFO_502_I{
				Shi502Netname:            ndr.WSTR(entry.Name),
				Shi502Type:               ndr.DWORD(entry.Type &^ clusterShareTypes),
				Shi502Remark:             ndr.WSTR(entry.Comment),
				Shi502MaxUses:            detail.Shi502MaxUses,
				Shi502CurrentUses:        detail.Shi502CurrentUses,
				Shi502Path:               detail.Shi502Path,
				Shi502SecurityDescriptor: detail.Shi502SecurityDescriptor,
			})
		}
		info.Level502 = &mssrvs.SHARE_INFO_502_CONTAINER{EntriesRead: ndr.DWORD(len(buffer)), Buffer: buffer}
	}

	return mssrvs.SHARE_ENUM_STRUCT{Level: ndr.DWORD(level), ShareInfo: info}
}

// fitEntries returns the longest prefix of entries whose reported size stays
// within budget, and whether anything was left out.
//
// Basic levels retain their one-entry minimum. A budget that cannot fit an
// extended entry returns no entries so the caller can retry with a larger buffer.
func fitEntries(entries []ShareEntry, level uint32, budget uint32, details map[string]mssrvs.SHARE_INFO_502_I) ([]ShareEntry, bool) {
	var used uint64
	for i, entry := range entries {
		size := entrySize(entry, level, details[entry.Name])
		if (i > 0 || level == 2 || level == 502) && used+size > uint64(budget) {
			return entries[:i], true
		}
		used += size
	}
	return entries, false
}

// entrySize is the number of bytes an entry contributes to an enumeration.
//
// It counts the entry's own NDR representation: the fixed part of the level's
// structure, plus the conformant-varying wide strings its members point at. The
// container's own header is not counted, since the budget the client sends
// describes the entries it wants.
func entrySize(entry ShareEntry, level uint32, detail mssrvs.SHARE_INFO_502_I) uint64 {
	switch level {
	case 0:
		// A referent identifier for the name.
		return 4 + wideStringSize(entry.Name)
	case 2:
		return 32 + wideStringSize(entry.Name) + wideStringSize(entry.Comment) + wideStringSize(string(detail.Shi502Path)) + wideStringSize("")
	case 502:
		size := 40 + wideStringSize(entry.Name) + wideStringSize(entry.Comment) + wideStringSize(string(detail.Shi502Path)) + wideStringSize("")
		if length := uint64(len(detail.Shi502SecurityDescriptor)); length != 0 {
			// The conformant count precedes the descriptor referent.
			size += 4 + ((length + 3) &^ 3)
		}
		return size
	default:
		// Referent identifiers for the name and the remark, and the type between
		// them.
		return 12 + wideStringSize(entry.Name) + wideStringSize(entry.Comment)
	}
}

// wideStringSize is the wire size of a [string] wchar_t* referent under NDR20:
// the maximum count, offset and actual count, then the characters and the
// terminator, padded to the next four-byte boundary.
func wideStringSize(value string) uint64 {
	characters := uint64(1)
	for _, r := range value {
		characters += uint64(utf16.RuneLen(r))
	}
	body := 2 * characters
	if remainder := body % 4; remainder != 0 {
		body += 4 - remainder
	}
	return 12 + body
}

// echoResumeHandle returns a resume handle carrying value when the client sent
// one, and nil when it did not.
//
// A client that passed no handle is not asking to resume, and answering with one
// would be describing a continuation it never requested.
func echoResumeHandle(requested *ndr.DWORD, value uint32) *ndr.DWORD {
	if requested == nil {
		return nil
	}
	handle := ndr.DWORD(value)
	return &handle
}
