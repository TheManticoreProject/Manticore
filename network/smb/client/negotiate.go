package client

import (
	"errors"
	"fmt"
	"net"

	"github.com/TheManticoreProject/Manticore/network/smb"
	"github.com/TheManticoreProject/Manticore/network/smb/common/transport"
	smb1 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/client"
	smb1dialects "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/dialects"
	smb1msg "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message"
	smb1commands "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	smb1flags "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/header/flags"
	smb1flags2 "github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/header/flags2"
	smb2 "github.com/TheManticoreProject/Manticore/network/smb/smb_v20/client"
	smb2dialects "github.com/TheManticoreProject/Manticore/network/smb/smb_v20/dialects"
	smb2msg "github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message"
	smb2commands "github.com/TheManticoreProject/Manticore/network/smb/smb_v20/message/commands"
)

// engineSupportsSMB2 reports whether the SMB2 engine can drive version v. The
// engine handles all dialects from SMB 2.0.2 through 3.1.1, including 3.x
// negotiate contexts (pre-auth integrity, encryption, signing, compression).
func engineSupportsSMB2(v smb.SMBProtocolVersion) bool {
	switch v {
	case smb.SMB_VERSION_2_0, smb.SMB_VERSION_2_0_2, smb.SMB_VERSION_2_1,
		smb.SMB_VERSION_3_0, smb.SMB_VERSION_3_0_2, smb.SMB_VERSION_3_1_1:
		return true
	}
	return false
}

// dialStrictOrder tries the preferred versions in order and returns the first
// the server accepts. Failed SMB negotiation can trigger a reconnect, while
// a failed Direct TCP dial ends the attempt. All the SMB2 dialects of
// the list resolve to a single engine attempt, made at the position of the first
// one, whose NEGOTIATE offers exactly those dialects; within that set the server
// selects its highest ([MS-SMB2] 3.3.5.4). The order between the SMB1 and SMB2
// families is honored exactly — SMB1 listed first wins even when the server
// supports SMB2 — and a dialect left out of the list is never negotiated.
func dialStrictOrder(host string, ip net.IP, port int, opts Options, prefs []smb.SMBProtocolVersion) (*Client, error) {
	triedSMB1, triedSMB2 := false, false
	var lastErr error
	attempted := false

	for _, v := range prefs {
		var (
			c   *Client
			err error
		)
		switch {
		case v == smb.SMB_VERSION_1_0:
			if triedSMB1 {
				continue
			}
			triedSMB1 = true
			c, err = dialSMB1(ip, host, port, opts)
		case engineSupportsSMB2(v):
			if triedSMB2 {
				continue
			}
			triedSMB2 = true
			c, err = dialSMB2(ip, host, port, opts, smb2DialectsFor(prefs))
		default:
			continue
		}

		attempted = true
		if err == nil {
			return c, nil
		}
		var dialErr *net.OpError
		if opts.Transport != TransportNetBIOS && errors.As(err, &dialErr) && dialErr.Op == "dial" {
			return nil, fmt.Errorf("failed to connect to %s: %w", host, err)
		}
		lastErr = err
	}

	if !attempted {
		return nil, fmt.Errorf("no supported protocol version in preference list for %s", host)
	}
	return nil, fmt.Errorf("no preferred dialect accepted by %s: %w", host, lastErr)
}

// wantedFamilies reports which engine families a preference list calls for, and
// which SMB2 markers the multi-protocol negotiate must carry. want2002 is set when
// SMB 2.0.2 is wanted, so the "SMB 2.002" marker lets a 2.0.2-only server select
// it. needWildcard is set when any dialect above 2.0.2 is wanted, because the
// "SMB 2.002" marker can only negotiate 2.0.2.
func wantedFamilies(prefs []smb.SMBProtocolVersion) (wantSMB1, want2002, needWildcard bool) {
	for _, v := range prefs {
		switch {
		case v == smb.SMB_VERSION_1_0:
			wantSMB1 = true
		case v == smb.SMB_VERSION_2_0 || v == smb.SMB_VERSION_2_0_2:
			want2002 = true
		case engineSupportsSMB2(v):
			needWildcard = true
		}
	}
	return wantSMB1, want2002, needWildcard
}

// dialHighestInSet performs a single SMB1 multi-protocol negotiate — one request
// offering the requested SMB1 and SMB2 dialect markers — and binds the engine for
// whatever the server selects (its highest within the offered set). The reply is
// dispatched on its protocol marker; an SMB2 wildcard reply triggers a second,
// native SMB2 negotiate to pin the concrete dialect.
func dialHighestInSet(host string, ip net.IP, port int, opts Options, prefs []smb.SMBProtocolVersion) (*Client, error) {
	wantSMB1, want2002, needWildcard := wantedFamilies(prefs)
	wantSMB2 := want2002 || needWildcard
	if !wantSMB1 && !wantSMB2 {
		return nil, fmt.Errorf("no supported protocol version in preference list for %s", host)
	}

	t := opts.newTransport(host)
	t.SetTimeout(opts.dialTimeout())
	if err := t.Connect(ip, port); err != nil {
		return nil, fmt.Errorf("failed to connect to %s: %w", host, err)
	}

	raw, offered, err := sendMultiProtocolNegotiate(t, wantSMB1, want2002, needWildcard)
	if err != nil {
		t.Close()
		return nil, err
	}
	if len(raw) < 4 || string(raw[1:4]) != "SMB" {
		t.Close()
		return nil, fmt.Errorf("unrecognized negotiate response from %s (% x)", host, raw[:min(4, len(raw))])
	}

	switch raw[0] {
	case 0xFF: // SMB1
		if !wantSMB1 {
			t.Close()
			return nil, fmt.Errorf("server selected SMB1 but it was not requested")
		}
		return finishSMB1(t, ip, host, port, opts, raw, offered)
	case 0xFE: // SMB2
		if !wantSMB2 {
			t.Close()
			return nil, fmt.Errorf("server selected SMB2 but it was not requested")
		}
		return finishSMB2(t, ip, host, port, opts, raw, smb2DialectsFor(prefs))
	default:
		t.Close()
		return nil, fmt.Errorf("unrecognized negotiate response protocol marker from %s (% x)", host, raw[:4])
	}
}

// sendMultiProtocolNegotiate builds and sends an SMB1 SMB_COM_NEGOTIATE offering
// the requested dialect markers, and returns the raw response together with the
// negotiate request command (its offered dialect list is needed to resolve an SMB1
// selection). Like a Windows client, it offers "SMB 2.002" when want2002 is true
// and "SMB 2.???" when needWildcard is true. Per [MS-SMB2] 3.3.5.3.1 a server
// supporting a dialect above 2.0.2 answers the wildcard with 0x02FF and expects a
// follow-up native SMB2 negotiate, while a 2.0.2-only server ignores the wildcard
// and selects 2.0.2 through "SMB 2.002".
func sendMultiProtocolNegotiate(t transport.Transport, wantSMB1, want2002, needWildcard bool) ([]byte, *smb1commands.NegotiateRequest, error) {
	req := smb1msg.NewMessage()
	req.Header.SetFlags(smb1flags.FLAGS_CANONICALIZED_PATHS | smb1flags.FLAGS_CASE_INSENSITIVE)
	req.Header.SetFlags2(smb1flags2.FLAGS2_UNICODE | smb1flags2.FLAGS2_NT_STATUS_ERROR_CODES | smb1flags2.FLAGS2_EXTENDED_SECURITY | smb1flags2.FLAGS2_LONG_NAMES_ALLOWED)

	neg := smb1commands.NewNegotiateRequest()
	if wantSMB1 {
		neg.Dialects.AddDialect(smb1dialects.DIALECT_NT_LM_0_12)
	}
	if want2002 {
		neg.Dialects.AddDialect(smb2DialectString2002)
	}
	if needWildcard {
		neg.Dialects.AddDialect(smb2DialectStringWildcard)
	}
	req.AddCommand(neg)

	marshalled, err := req.Marshal()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to marshal multi-protocol negotiate: %w", err)
	}
	if _, err := t.Send(marshalled); err != nil {
		return nil, nil, fmt.Errorf("failed to send multi-protocol negotiate: %w", err)
	}
	raw, err := t.Receive()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to receive negotiate response: %w", err)
	}
	return raw, neg, nil
}

// finishSMB1 parses the SMB1 negotiate response, hands the live transport to the
// SMB1 engine, and applies the response (SMB1 cannot renegotiate).
func finishSMB1(t transport.Transport, ip net.IP, host string, port int, opts Options, raw []byte, offered *smb1commands.NegotiateRequest) (*Client, error) {
	respMsg := smb1msg.NewMessage()
	respMsg.AddCommand(offered) // attach the negotiate command so Unmarshal decodes the response
	if err := respMsg.Unmarshal(raw); err != nil {
		t.Close()
		return nil, fmt.Errorf("failed to parse SMB1 negotiate response: %w", err)
	}
	resp, ok := respMsg.Command.(*smb1commands.NegotiateResponse)
	if !ok {
		t.Close()
		return nil, fmt.Errorf("unexpected SMB1 negotiate response command: %T", respMsg.Command)
	}

	engine := smb1.NewFromTransport(t, ip, port)
	if net.ParseIP(host) == nil {
		engine.Connection.ServerName = host
	}
	if opts.Workstation != "" {
		engine.Workstation = opts.Workstation
	}
	if err := engine.ApplyNegotiateResponse(resp, offered.Dialects); err != nil {
		t.Close()
		return nil, err
	}
	t.SetTimeout(0) // negotiation is done; lift the per-attempt bound
	return &Client{backend: newSMB1Backend(engine), host: host, port: port, opts: opts}, nil
}

// finishSMB2 parses the SMB2 negotiate response and hands the live transport to
// the SMB2 engine.
//
// Two paths:
//   - Concrete dialect (2.0.2 through 3.1.1): the response is applied directly.
//   - Wildcard (0x02FF): the server responded to the "SMB 2.???" marker and
//     expects a follow-up native SMB2 negotiate. The engine sends its own
//     NEGOTIATE offering the full dialect range (2.0.2–3.1.1) with 3.1.1
//     contexts, and the server's reply pins the concrete dialect.
func finishSMB2(t transport.Transport, ip net.IP, host string, port int, opts Options, raw []byte, offered []smb2dialects.Dialect) (*Client, error) {
	respMsg := smb2msg.NewMessage()
	if _, err := respMsg.Header.Unmarshal(raw); err != nil {
		t.Close()
		return nil, fmt.Errorf("failed to parse SMB2 negotiate response header: %w", err)
	}
	if _, err := respMsg.Unmarshal(raw); err != nil {
		t.Close()
		return nil, fmt.Errorf("failed to parse SMB2 negotiate response: %w", err)
	}
	resp, ok := respMsg.Command.(*smb2commands.NegotiateResponse)
	if !ok {
		t.Close()
		return nil, fmt.Errorf("unexpected SMB2 negotiate response command: %T", respMsg.Command)
	}

	engine := smb2.NewFromTransport(t, ip, port)
	engine.Connection.ServerName = host
	if opts.Workstation != "" {
		engine.Workstation = opts.Workstation
	}

	// A multi-protocol negotiate offers SMB2 only as the "SMB 2.002" and
	// "SMB 2.???" strings, so the server can answer only the wildcard ([MS-SMB2]
	// 3.3.5.3.1) or 2.0.2 (3.3.5.3.2), and each only if its string was offered: the
	// wildcard is offered exactly when the preferences hold a dialect above
	// 2.0.2.
	offered2002, offeredWildcard := false, false
	for _, d := range offered {
		if d == smb2dialects.SMB2_DIALECT_2_0_2 {
			offered2002 = true
		} else {
			offeredWildcard = true
		}
	}
	switch {
	case resp.DialectRevision == smb2dialects.SMB2_DIALECT_WILDCARD && !offeredWildcard:
		t.Close()
		return nil, fmt.Errorf("server answered the SMB2 wildcard, which the multi-protocol negotiate did not offer")
	case resp.DialectRevision != smb2dialects.SMB2_DIALECT_WILDCARD &&
		(resp.DialectRevision != smb2dialects.SMB2_DIALECT_2_0_2 || !offered2002):
		t.Close()
		return nil, fmt.Errorf("server selected SMB2 dialect 0x%04x, which the multi-protocol negotiate did not offer", uint16(resp.DialectRevision))
	}

	if resp.DialectRevision == smb2dialects.SMB2_DIALECT_WILDCARD {
		// Wildcard response — perform a follow-up native SMB2 negotiate on the
		// same transport, offering the SMB2 dialects of the preference list (with
		// the 3.1.1 negotiate contexts when 3.1.1 is among them). The
		// multi-protocol negotiate consumed MessageId 0, so [MS-SMB2] 3.2.5.2
		// requires this request to use sequence number 1.
		offerDialects(engine, offered)
		engine.Connection.MessageId = 1
		if err := engine.Negotiate(); err != nil {
			t.Close()
			return nil, fmt.Errorf("follow-up SMB2 negotiate after wildcard: %w", err)
		}
	} else {
		if v, ok := versionForSMB2Dialect(resp.DialectRevision); !ok || !engineSupportsSMB2(v) {
			t.Close()
			return nil, fmt.Errorf("server selected SMB2 dialect 0x%04x, which the engine cannot drive", uint16(resp.DialectRevision))
		}
		engine.ApplyNegotiateResponse(resp)
	}

	t.SetTimeout(0) // negotiation is done; lift the per-attempt bound
	return &Client{backend: newSMB2Backend(engine), host: host, port: port, opts: opts}, nil
}
