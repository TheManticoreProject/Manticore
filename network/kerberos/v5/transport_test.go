package kerberos

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/TheManticoreProject/Manticore/network/kerberos/v5/messages"
)

// mustMarshalKRBError builds a wire KRB-ERROR with the given error code.
func mustMarshalKRBError(t *testing.T, code int) []byte {
	t.Helper()
	e := &messages.KRBError{
		ErrorCode: code,
		STime:     time.Now().UTC(),
		Realm:     "CORP.LOCAL",
		SName:     srvName("krbtgt", "CORP.LOCAL"),
	}
	b, err := e.Marshal()
	if err != nil {
		t.Fatalf("marshal KRB-ERROR: %v", err)
	}
	return b
}

// startTCPKDC runs a loopback TCP "KDC" that reads one RFC 4120 length-framed
// request and replies with reply. It returns the listening port and a cleanup.
func startTCPKDC(t *testing.T, reply []byte) (int, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return serveTCPKDC(ln, reply)
}

// serveTCPKDC answers every connection accepted on ln like startTCPKDC does.
func serveTCPKDC(ln net.Listener, reply []byte) (int, func()) {
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				if _, err := readTCPFramed(c); err == nil {
					_ = writeTCPFramed(c, reply)
				}
			}(conn)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, func() { ln.Close() }
}

// TestKDCSendAddrReturnsTCPProtocolError verifies that a complete KRB-ERROR
// received over TCP is returned to the caller. The KDC transport is TCP by
// default (Windows Vista+ / Impacket), so the loopback server speaks TCP.
func TestKDCSendAddrReturnsTCPProtocolError(t *testing.T) {
	want := mustMarshalKRBError(t, messages.ErrPreauthRequired)
	port, cleanup := startTCPKDC(t, want)
	defer cleanup()

	got, err := kdcSendAddr("127.0.0.1", port, []byte{0x01})
	if err != nil {
		t.Fatalf("kdcSendAddr: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("kdcSendAddr returned %x, want TCP KRB-ERROR %x", got, want)
	}
}

// TestKDCSendAddrUsesTCPNotUDP guards the IoC/malfunction fix: the client must
// use TCP and send no UDP datagram, so Kerberos works where UDP/88 is filtered.
// A UDP socket bound to the same port records any datagram; it must stay silent.
func TestKDCSendAddrUsesTCPNotUDP(t *testing.T) {
	want := mustMarshalKRBError(t, messages.ErrPreauthRequired)
	udp, ln := listenUDPAndTCPOnSamePort(t)
	defer udp.Close()
	port, cleanup := serveTCPKDC(ln, want)
	defer cleanup()

	gotUDP := make(chan struct{}, 1)
	go func() {
		buf := make([]byte, 64)
		if _, _, err := udp.ReadFromUDP(buf); err == nil {
			gotUDP <- struct{}{}
		}
	}()

	got, err := kdcSendAddr("127.0.0.1", port, []byte{0x01})
	if err != nil {
		t.Fatalf("kdcSendAddr over TCP: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("kdcSendAddr returned %x, want %x", got, want)
	}

	_ = udp.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	select {
	case <-gotUDP:
		t.Fatal("client sent a UDP datagram; the KDC transport must be TCP by default")
	case <-time.After(250 * time.Millisecond):
	}
}

// listenUDPAndTCPOnSamePort binds a loopback UDP socket and a TCP listener that
// share one port number, so a UDP watcher can catch stray datagrams sent to the
// TCP KDC's port. The UDP port is allocated first: the OS only hands out
// ephemeral UDP ports that are usable for UDP, whereas a port chosen for TCP can
// be taken by another UDP socket or fall in a UDP-only excluded port range on
// Windows (WSAEACCES). The TCP bind on that number can still fail, so a new
// pair is tried until both binds succeed.
func listenUDPAndTCPOnSamePort(t *testing.T) (*net.UDPConn, net.Listener) {
	t.Helper()
	var lastErr error
	for attempt := 0; attempt < 50; attempt++ {
		udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
		if err != nil {
			t.Fatal(err)
		}
		port := udp.LocalAddr().(*net.UDPAddr).Port
		ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err == nil {
			return udp, ln
		}
		udp.Close()
		lastErr = err
	}
	t.Fatalf("no loopback port free for both UDP and TCP: %v", lastErr)
	return nil, nil
}

// TestResolveKDCAddrsIPLiteral verifies IP literals (IPv4 and IPv6) pass through
// without a DNS lookup, so no resolver is required.
func TestResolveKDCAddrsIPLiteral(t *testing.T) {
	for _, ip := range []string{"10.7.0.10", "::1", "fe80::1"} {
		addrs, err := resolveKDCAddrs(nil, ip)
		if err != nil {
			t.Fatalf("resolveKDCAddrs(%q): %v", ip, err)
		}
		if len(addrs) != 1 || addrs[0] != ip {
			t.Errorf("resolveKDCAddrs(%q) = %v, want [%q]", ip, addrs, ip)
		}
	}
}

func TestKDCSendAddrHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := kdcSendAddrContext(ctx, "127.0.0.1", 88, []byte{0x01}, time.Hour)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("kdcSendAddrContext error = %v, want context.Canceled", err)
	}
}

func TestKDCSendAddrHonorsTimeout(t *testing.T) {
	// A TCP listener that accepts the connection but never replies, so the read
	// blocks until the operation deadline fires.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
		}
	}()

	start := time.Now()
	_, err = kdcSendAddrContext(context.Background(), "127.0.0.1", ln.Addr().(*net.TCPAddr).Port, []byte{0x01}, 25*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("kdcSendAddrContext error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("configured timeout took %s", elapsed)
	}
}

func TestKerberosClientOperationControls(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := NewClient("alice", "corp.local", "127.0.0.1").WithContext(ctx).WithTimeout(125 * time.Millisecond)

	gotCtx, gotTimeout := c.contextAndTimeout()
	if gotCtx != ctx || gotTimeout != 125*time.Millisecond {
		t.Fatalf("contextAndTimeout = (%v, %s), want configured context and 125ms", gotCtx, gotTimeout)
	}
	cancel()
	if _, err := c.sendToRealm(c.realm, []byte{0x01}); !errors.Is(err, context.Canceled) {
		t.Fatalf("client transport error = %v, want context.Canceled", err)
	}
}

func TestKDCSendEndpointsFailsOverAfterSilentTCPPeer(t *testing.T) {
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	received, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		c, err := first.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		if _, err := readTCPFramed(c); err != nil {
			return
		}
		close(received)
		// Hold the connection until the client abandons the attempt.
		var buf [1]byte
		_, _ = c.Read(buf[:])
	}()
	defer func() {
		first.Close()
		<-done
	}()
	want := mustMarshalKRBError(t, messages.ErrPreauthRequired)
	port, cleanup := startTCPKDC(t, want)
	defer cleanup()
	endpoints := []kdcEndpoint{
		{host: "127.0.0.1", port: first.Addr().(*net.TCPAddr).Port},
		{host: "127.0.0.1", port: port},
	}
	reply, err := kdcSendEndpointsContext(context.Background(), nil, endpoints, []byte{1}, 400*time.Millisecond)
	select {
	case <-received:
	default:
		t.Fatal("first KDC did not receive the request")
	}
	if err != nil || !bytes.Equal(reply, want) {
		t.Fatalf("reply = %x, error = %v; want the second KDC's reply", reply, err)
	}
}
