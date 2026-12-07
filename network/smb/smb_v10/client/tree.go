package client

import (
	"fmt"

	"github.com/TheManticoreProject/Manticore/encoding/utf16"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/commands/codes"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/message/header/flags"
	"github.com/TheManticoreProject/Manticore/network/smb/smb_v10/types"
)

const (
	// MS-SMB section 2.2.4.7.1 defines these request flags.
	treeConnectAndxExtendedSignatures = 0x0004
	treeConnectAndxExtendedResponse   = 0x0008

	// MS-SMB section 2.2.4.7.2 defines this OptionalSupport flag.
	treeConnectExtendedSignaturesSupported = 0x0020
)

// TreeConnect represents an established tree connect between the client and share on the server
type TreeConnect struct {
	Connection *Connection // The SMB connection associated with this tree connect
	ShareName  string      // The share name corresponding to this tree connect
	TreeID     uint16      // The TreeID (TID) that identifies this tree connect
	Session    *Session    // A reference to the session on which this tree connect was established
	IsDfsShare bool        // A Boolean that, if set, indicates that the tree connect was established to a DFS share
}

func (c *Client) TreeConnect(shareName string) error {
	if c.Session == nil {
		return fmt.Errorf("no session established")
	}

	requestMsg := message.NewMessage()
	requestMsg.Header.Command = codes.SMB_COM_TREE_CONNECT_ANDX
	requestMsg.Header.Flags = flags.Flags(flags.FLAGS_CANONICALIZED_PATHS | flags.FLAGS_CASE_INSENSITIVE)
	requestMsg.Header.Flags2 = c.postAuthenticationFlags2()
	requestMsg.Header.SetPID(clientProcessID)
	requestMsg.Header.MID = c.Connection.nextMID()
	requestMsg.Header.TID = 65535
	requestMsg.Header.UID = c.Session.SessionUID

	treeConnectCmd := commands.NewTreeConnectAndxRequest()

	treeConnectCmd.Password = []types.UCHAR{}
	treeConnectCmd.PasswordLength = types.USHORT(0x0000)

	// The share path is a name like any other: it must be carried in the encoding
	// the header declares. With a one-byte null password ahead of it the path
	// begins at header offset 44, which is already even, so a Unicode path needs
	// no alignment byte here.
	host := c.Connection.ServerName
	if host == "" {
		host = c.Connection.Server.Host.String()
	}
	uncPath := "\\\\" + host + "\\" + shareName
	if c.useUnicode() {
		treeConnectCmd.Path = []types.UCHAR(append(utf16.EncodeUTF16LE(uncPath), 0x00, 0x00))
	} else {
		treeConnectCmd.Path = []types.UCHAR(uncPath + "\x00")
	}

	treeConnectCmd.Service = []types.UCHAR("?????" + "\x00")

	treeConnectCmd.Flags = treeConnectAndxExtendedResponse | treeConnectAndxExtendedSignatures
	treeConnectCmd.Pad = []types.UCHAR{}

	requestMsg.AddCommand(treeConnectCmd)

	marshalledMessage, err := requestMsg.Marshal()
	if err != nil {
		return fmt.Errorf("failed to marshal tree connect message: %v", err)
	}

	// Sign the request in place when message signing is active for this connection.
	responseSeq, _ := c.signOutgoing(marshalledMessage)

	_, err = c.Transport.Send(marshalledMessage)
	if err != nil {
		return fmt.Errorf("failed to send tree connect message: %v", err)
	}

	rawResponseMessage, err := c.Transport.Receive()
	if err != nil {
		return fmt.Errorf("failed to receive tree connect message: %v", err)
	}

	if err = c.verifyIncoming(rawResponseMessage, responseSeq); err != nil {
		return fmt.Errorf("tree connect: %v", err)
	}

	responseMsg := message.NewMessage()
	err = responseMsg.Unmarshal(rawResponseMessage)
	if err != nil {
		return fmt.Errorf("failed to unmarshal tree connect message: %v", err)
	}

	if responseMsg.Header.Command != codes.SMB_COM_TREE_CONNECT_ANDX {
		return fmt.Errorf("unexpected response command: 0x%02x", responseMsg.Header.Command)
	}

	if responseMsg.Header.Status != 0x00 {
		return fmt.Errorf("tree connect failed: 0x%08x", responseMsg.Header.Status)
	}

	treeConnectResponse, ok := responseMsg.Command.(*commands.TreeConnectAndxResponse)
	if !ok {
		return fmt.Errorf("failed to cast response command to TreeConnectAndxResponse")
	}

	if treeConnectResponse.OptionalSupport&treeConnectExtendedSignaturesSupported != 0 {
		c.Session.protectSessionKey()
	}

	if c.Connection.TreeConnectTable == nil {
		c.Connection.TreeConnectTable = make(map[uint16]interface{})
	}
	c.Connection.TreeConnectTable[responseMsg.Header.TID] = treeConnectResponse

	// Select this tree as the current one for subsequent commands (file I/O, etc.).
	if c.Session != nil {
		c.Session.TreeID = responseMsg.Header.TID
	}

	return nil
}
