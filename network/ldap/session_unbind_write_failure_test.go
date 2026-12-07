package ldap

import (
	"bytes"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	ber "github.com/go-asn1-ber/asn1-ber"
	ldapv3 "github.com/go-ldap/ldap/v3"
)

type unbindWriteFailureConn struct {
	net.Conn
	attempted chan []byte
}

func (c *unbindWriteFailureConn) Write(data []byte) (int, error) {
	c.attempted <- bytes.Clone(data)
	return 0, io.ErrClosedPipe
}

func TestSessionCloseReturnsAfterUnbindWriteFailure(t *testing.T) {
	local, peer := net.Pipe()
	defer local.Close()
	defer peer.Close()
	if err := peer.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}

	// Force the shutdown error at the write. This exercises the orphaned
	// request context without depending on which Close goroutine wins a race.
	transport := &unbindWriteFailureConn{Conn: local, attempted: make(chan []byte, 1)}
	connection := ldapv3.NewConn(transport, false)
	connection.Start()
	session := NewSessionFromConn(connection)

	closed := make(chan struct{})
	go func() {
		session.Close()
		close(closed)
	}()

	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	select {
	case data := <-transport.attempted:
		packet, err := ber.DecodePacketErr(data)
		if err != nil {
			t.Fatal(err)
		}
		if len(packet.Children) != 2 || packet.Children[1].Tag != ldapv3.ApplicationUnbindRequest {
			t.Fatalf("want an UnbindRequest, got %x", data)
		}
	case <-deadline.C:
		t.Fatal("no UnbindRequest write was attempted")
	}

	select {
	case <-closed:
	case <-deadline.C:
		t.Fatal("Session.Close blocked after the UnbindRequest write failed")
	}
	var data [1]byte
	if _, err := peer.Read(data[:]); !errors.Is(err, io.EOF) {
		t.Errorf("peer read after Session.Close returned %v, want EOF", err)
	}
}
