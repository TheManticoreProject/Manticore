package negotiate_test

import (
	"encoding/binary"
	"testing"

	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/message/negotiate/flags"
	"github.com/TheManticoreProject/Manticore/crypto/spnego/ntlm/version"
)

func TestVersionedNegotiateOmitsOEMIdentity(t *testing.T) {
	const supplied = flags.NTLMSSP_NEGOTIATE_OEM_DOMAIN_SUPPLIED | flags.NTLMSSP_NEGOTIATE_OEM_WORKSTATION_SUPPLIED
	clientVersion := &version.Version{ProductMajorVersion: 10, NTLMRevision: version.NTLMSSP_REVISION_W2K3}
	for _, tc := range []struct {
		name    string
		options flags.NegotiateFlags
	}{
		{name: "implicit version flag"},
		{name: "explicit version and identity flags", options: flags.NTLMSSP_NEGOTIATE_VERSION | supplied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := negotiate.CreateNegotiateMessage("Example.Test", "client01", flags.NTLMSSP_NEGOTIATE_NTLM|tc.options, clientVersion)
			if err != nil {
				t.Fatal(err)
			}
			wire, err := msg.Marshal()
			if err != nil {
				t.Fatal(err)
			}
			const headerSize = 40
			if len(wire) < headerSize {
				t.Fatalf("NEGOTIATE size = %d, want at least %d", len(wire), headerSize)
			}
			gotFlags := flags.NegotiateFlags(binary.LittleEndian.Uint32(wire[12:16]))
			wantFlags := flags.NTLMSSP_NEGOTIATE_NTLM | flags.NTLMSSP_NEGOTIATE_VERSION
			if gotFlags != wantFlags {
				t.Errorf("NEGOTIATE flags = %#08x, want %#08x", uint32(gotFlags), uint32(wantFlags))
			}
			if domainLen, workstationLen := binary.LittleEndian.Uint16(wire[16:18]), binary.LittleEndian.Uint16(wire[24:26]); domainLen != 0 || workstationLen != 0 {
				t.Errorf("OEM domain and workstation lengths = %d and %d, want zero for both", domainLen, workstationLen)
			}
			if len(wire) != headerSize {
				t.Errorf("NEGOTIATE size = %d, want %d with no OEM payload", len(wire), headerSize)
			}
		})
	}
}
