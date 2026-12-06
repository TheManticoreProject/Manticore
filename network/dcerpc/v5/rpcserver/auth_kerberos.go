package rpcserver

import (
	"fmt"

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
	bare := len(token) != 0 && token[0] == 0x6e
	if bare {
		wrapped, err := gssapi.WrapToken(gssapi.TokIDAPReq, token)
		if err != nil {
			return nil, nil, err
		}
		token = wrapped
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
