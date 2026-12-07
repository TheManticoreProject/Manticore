package server

import (
	"encoding/binary"
	"fmt"
	"net/netip"

	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v20/security"
	"github.com/TheManticoreProject/Manticore/windows/errors/nt_status"
)

// NetworkInterface describes one address at which the server accepts SMB.
// Addresses on the same interface share its index, link speed and RSS setting.
type NetworkInterface struct {
	Index     uint32
	Address   netip.Addr
	LinkSpeed uint64 // bits per second
	RSS       bool   // receive-side scaling
}

func encodeNetworkInterfaces(interfaces []NetworkInterface) ([]byte, error) {
	const entrySize = 152
	if len(interfaces) == 0 {
		return nil, nil
	}
	if uint64(len(interfaces)) > uint64(^uint32(0))/entrySize || len(interfaces) > int(^uint(0)>>1)/entrySize {
		return nil, fmt.Errorf("too many SMB network interface addresses")
	}
	output := make([]byte, len(interfaces)*entrySize)
	byIndex := make(map[uint32]NetworkInterface, len(interfaces))
	addresses := make(map[netip.Addr]struct{}, len(interfaces))
	for i, entry := range interfaces {
		address := entry.Address.Unmap()
		if entry.Index == 0 || !address.IsValid() || address.IsUnspecified() || address.IsMulticast() || address.Zone() != "" {
			return nil, fmt.Errorf("invalid SMB network interface index or address at entry %d", i)
		}
		if _, exists := addresses[address]; exists {
			return nil, fmt.Errorf("duplicate SMB network interface address %s", address)
		}
		if previous, exists := byIndex[entry.Index]; exists && (previous.RSS != entry.RSS || previous.LinkSpeed != entry.LinkSpeed) {
			return nil, fmt.Errorf("inconsistent configuration for SMB network interface index %d", entry.Index)
		}
		addresses[address] = struct{}{}
		byIndex[entry.Index] = entry

		record := output[i*entrySize : (i+1)*entrySize]
		if i+1 < len(interfaces) {
			binary.LittleEndian.PutUint32(record[:4], entrySize)
		}
		binary.LittleEndian.PutUint32(record[4:8], entry.Index)
		if entry.RSS {
			binary.LittleEndian.PutUint32(record[8:12], 1)
		}
		binary.LittleEndian.PutUint64(record[16:24], entry.LinkSpeed)

		// MS-SMB2 2.2.32.5.1 uses a little-endian address family
		// followed by the network-order socket address and reserved zeros.
		if address.Is4() {
			binary.LittleEndian.PutUint16(record[24:26], 2)
			ip := address.As4()
			copy(record[28:32], ip[:])
		} else {
			binary.LittleEndian.PutUint16(record[24:26], 23)
			ip := address.As16()
			copy(record[32:48], ip[:])
		}
	}
	return output, nil
}

func (c *Connection) queryNetworkInterfaces(r *request, req *commands.IoctlRequest, resp *response) nt_status.NT_STATUS {
	info := c.server.networkInterfaceInfo
	if !security.IsSMB3(c.dialect) || len(info) == 0 {
		return nt_status.NT_STATUS_NOT_SUPPORTED
	}
	if r.session == nil || (!r.encrypted && (!r.header.Flags.IsSigned() || len(r.session.signingKey) == 0)) {
		return nt_status.NT_STATUS_ACCESS_DENIED
	}
	input := uint64(len(req.Input))
	maxInput, maxOutput := uint64(req.MaxInputResponse), uint64(req.MaxOutputResponse)
	payload := max(input+uint64(req.ReceivedOutputCount), maxInput+maxOutput)
	if (input != 0 && req.ReceivedInputOffset%8 != 0) ||
		max(input, maxInput, maxOutput) > uint64(c.maxTransactSize) || !c.hasPayloadCredits(r.header.CreditCharge, payload) {
		return nt_status.NT_STATUS_INVALID_PARAMETER
	}
	if uint64(len(info)) > maxOutput {
		return nt_status.NT_STATUS_BUFFER_TOO_SMALL
	}
	answer := commands.NewIoctlResponse()
	answer.CtlCode = req.CtlCode
	answer.FileId = req.FileId
	answer.Output = info
	resp.command = answer
	return nt_status.NT_STATUS_SUCCESS
}
