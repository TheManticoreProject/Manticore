package rpcserver

import (
	"encoding/binary"
	"fmt"

	"github.com/TheManticoreProject/Manticore/crypto/spnego"
	"github.com/TheManticoreProject/Manticore/network/dcerpc/v5/pdu"
	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/gssapi"
)

// EnableKerberos makes the endpoint accept Kerberos CONNECT binds for the
// configured service principal. Call before opening associations. Configure
// service long-term keys or a keytab and keep the options immutable while serving.
func (d *Dispatcher) EnableKerberos(options gssapi.AcceptOptions) {
	options.AllowDCEStyle = true
	d.kerberos = &options
}

func (d *Dispatcher) startKerberosConnect(trailer *pdu.SecTrailer, token []byte) (*authState, []byte, error) {
	if d.kerberos == nil {
		return nil, nil, fmt.Errorf("this endpoint does not accept Kerberos")
	}
	if trailer.AuthLevel != pdu.AuthLevelConnect {
		return nil, nil, fmt.Errorf("raw Kerberos requires the CONNECT authentication level")
	}

	// Native Windows RPC can send a bare APPLICATION[14] AP-REQ. Preserve
	// that framing in its AP-REP while reusing the normal GSS verifier.
	token, bare, err := wrapBareAPReq(token)
	if err != nil {
		return nil, nil, err
	}
	reply, ctx, err := gssapi.AcceptSecContext(token, *d.kerberos)
	if err != nil {
		return nil, nil, err
	}
	if bare && len(reply) != 0 {
		if _, reply, err = gssapi.UnwrapToken(reply); err != nil {
			return nil, nil, err
		}
	}
	state := &authState{
		authType: trailer.AuthType, authLevel: trailer.AuthLevel, contextID: trailer.AuthContextID,
		established: !ctx.AwaitingDCEReply(),
	}
	if !state.established {
		state.kerberos = ctx
	}
	return state, reply, nil
}

func wrapBareAPReq(token []byte) ([]byte, bool, error) {
	const applicationAPReq = 0x6e
	if len(token) != 0 && token[0] == applicationAPReq {
		wrapped, err := gssapi.WrapToken(gssapi.TokIDAPReq, token)
		return wrapped, true, err
	}
	return token, false, nil
}

func (d *Dispatcher) startSPNEGOKerberos(trailer *pdu.SecTrailer, init *spnego.NegTokenInit, packetFlags pdu.PFCFlags) (*authState, []byte, error) {
	privacy := trailer.AuthLevel == pdu.AuthLevelPktPrivacy
	if (!privacy && trailer.AuthLevel != pdu.AuthLevelPktIntegrity) || !packetFlags.Has(pdu.PFCSupportHeaderSign) {
		return nil, nil, fmt.Errorf("Kerberos SPNEGO requires packet protection with header signing")
	}
	token, _, err := wrapBareAPReq(init.MechToken)
	if err != nil {
		return nil, nil, err
	}
	options := *d.kerberos
	options.EnforceSequence = true
	reply, ctx, err := gssapi.AcceptSecContext(token, options)
	if err != nil {
		return nil, nil, err
	}
	const checksumFlagsOffset = 20
	flags := binary.LittleEndian.Uint32(ctx.Authenticator().Cksum.Checksum[checksumFlagsOffset:])
	if !ctx.AwaitingDCEReply() || flags&gssapi.GSSIntegFlag == 0 {
		return nil, nil, fmt.Errorf("Kerberos did not negotiate DCE-style integrity")
	}
	if privacy && (flags&gssapi.GSSConfFlag == 0 || ctx.SignOnlyWrapTokenLen() == 0) {
		return nil, nil, fmt.Errorf("Kerberos did not negotiate supported DCE-style confidentiality")
	}
	_, apRep, err := gssapi.UnwrapToken(reply)
	if err != nil {
		return nil, nil, err
	}
	offer, err := spnego.MarshalMechTypeList(init.MechTypes)
	if err != nil {
		return nil, nil, err
	}
	response, err := spnego.NewNegTokenResp(spnego.NegStateAcceptIncomplete, init.MechTypes[0], apRep).Marshal()
	if err != nil {
		return nil, nil, err
	}
	wrapped, err := (&spnego.SecurityBlob{Data: response}).Marshal()
	if err != nil {
		return nil, nil, err
	}
	return &authState{
		authType: trailer.AuthType, authLevel: trailer.AuthLevel, contextID: trailer.AuthContextID,
		kerberos: ctx, kerberosMechList: offer,
	}, wrapped, nil
}

func (s *authState) nextSPNEGOKerberos(token []byte) ([]byte, error) {
	third, err := parseSPNEGOContinuation(token)
	if err != nil {
		return nil, err
	}
	if err := s.kerberos.AcceptDCEReply(third.ResponseToken); err != nil {
		return nil, err
	}
	completion := spnego.NewNegTokenResp(spnego.NegStateAcceptCompleted, nil, nil)
	if len(third.MechListMIC) != 0 {
		if err := s.kerberos.VerifyMIC(s.kerberosMechList, third.MechListMIC); err != nil {
			return nil, err
		}
		completion.MechListMIC, err = s.kerberos.MakeMIC(s.kerberosMechList)
		if err != nil {
			return nil, err
		}
	} else {
		s.kerberos.ResetSendSeq(0)
	}
	response, err := completion.Marshal()
	if err != nil {
		return nil, err
	}
	wrapped, err := (&spnego.SecurityBlob{Data: response}).Marshal()
	if err != nil {
		return nil, err
	}
	s.kerberosMechList = nil
	s.established = true
	return wrapped, nil
}
