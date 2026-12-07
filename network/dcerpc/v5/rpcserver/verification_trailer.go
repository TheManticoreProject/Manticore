package rpcserver

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/TheManticoreProject/Manticore/network/dcerpc/syntax"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
)

var verificationTrailerSignature = [...]byte{0x8a, 0xe3, 0x13, 0x71, 0x02, 0xf4, 0x36, 0x71}

const (
	verificationBitmask      = 1
	verificationPresentation = 2
	verificationHeader       = 3
	verificationEnd          = 0x4000
	verificationMustProcess  = 0x8000
)

// verifyPresentation checks the signed verification trailer after all request
// fragments have been authenticated and assembled (MS-RPCE 2.2.2.13).
// The first call on a context has to prove which interface it negotiated.
func (s *authState) verifyPresentation(request *pdu.Request, service Service, finalFragmentStart int) ([]byte, error) {
	stub := request.Stub
	// The trailer must be 4-byte aligned within the final wire fragment.
	finalStub := stub[finalFragmentStart:]
	_, verified := s.verifiedPresentations[request.ContextID]
	for end := len(finalStub); ; {
		offset := bytes.LastIndex(finalStub[:end], verificationTrailerSignature[:])
		if offset < 0 {
			if verified {
				return stub, nil
			}
			return nil, fmt.Errorf("initial call has no presentation verification")
		}
		end = offset
		data := finalStub[offset+len(verificationTrailerSignature):]
		if offset%4 != 0 || !completeVerificationTrailer(data) {
			continue
		}
		matches, err := verifyTrailerCommands(data, request, service)
		if err != nil {
			return nil, err
		}
		if !verified && !matches {
			return nil, fmt.Errorf("initial call has no presentation context command")
		}
		if matches {
			if s.verifiedPresentations == nil {
				s.verifiedPresentations = make(map[uint16]struct{})
			}
			s.verifiedPresentations[request.ContextID] = struct{}{}
		}
		return stub[:finalFragmentStart+offset], nil
	}
}

// A signature found in application data only denotes a trailer when complete
// command framing runs from it to the end of the signed request.
func completeVerificationTrailer(data []byte) bool {
	for len(data) >= 4 {
		command := binary.LittleEndian.Uint16(data[:2])
		size := int(binary.LittleEndian.Uint16(data[2:4]))
		data = data[4:]
		if size > len(data) || size%4 != 0 {
			return false
		}
		data = data[size:]
		if command&verificationEnd != 0 {
			return len(data) == 0
		}
	}
	return false
}

func verifyTrailerCommands(data []byte, request *pdu.Request, service Service) (bool, error) {
	var seen uint8
	for len(data) != 0 {
		command := binary.LittleEndian.Uint16(data[:2])
		size := int(binary.LittleEndian.Uint16(data[2:4]))
		data = data[4:]
		value := data[:size]
		data = data[size:]
		id := command &^ (verificationEnd | verificationMustProcess)
		if id >= verificationBitmask && id <= verificationHeader {
			bit := uint8(1 << id)
			if seen&bit != 0 {
				return false, fmt.Errorf("duplicate verification trailer command %d", id)
			}
			seen |= bit
		}

		switch id {
		case verificationBitmask:
			// The client's header-signing offer was checked at bind time.
			if len(value) != 4 {
				return false, fmt.Errorf("invalid verification trailer bitmask length")
			}
		case verificationPresentation:
			if !matchesPresentation(value, service.AbstractSyntax()) {
				return false, fmt.Errorf("verification trailer presentation does not match the bound interface")
			}
		case verificationHeader:
			if len(value) != 16 || value[0] != byte(request.Header.PacketType) ||
				!bytes.Equal(value[4:8], request.Header.DataRepresentation[:]) ||
				binary.LittleEndian.Uint32(value[8:12]) != request.Header.CallID ||
				binary.LittleEndian.Uint16(value[12:14]) != request.ContextID ||
				binary.LittleEndian.Uint16(value[14:16]) != request.Opnum {
				return false, fmt.Errorf("verification trailer header does not match the request")
			}
		default:
			if command&verificationMustProcess != 0 {
				return false, fmt.Errorf("unsupported required verification trailer command %d", id)
			}
		}

	}
	return seen&(1<<verificationPresentation) != 0, nil
}

func matchesPresentation(data []byte, want syntax.SyntaxID) bool {
	if len(data) != 2*syntax.Size {
		return false
	}
	var interfaceID, transferID syntax.SyntaxID
	if _, err := interfaceID.Unmarshal(data[:syntax.Size]); err != nil || !interfaceID.Equal(want) {
		return false
	}
	_, err := transferID.Unmarshal(data[syntax.Size:])
	return err == nil && transferID.Equal(syntax.NDRTransferSyntax())
}
