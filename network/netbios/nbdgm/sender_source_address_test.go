package nbdgm

import (
	"net"
	"testing"
	"time"
)

func TestSenderUsesBoundSourceAddress(t *testing.T) {
	loopback := net.IPv4(127, 0, 0, 1)
	receiver, err := net.ListenUDP("udp4", &net.UDPAddr{IP: loopback})
	if err != nil {
		t.Fatal(err)
	}
	defer receiver.Close()
	dest := receiver.LocalAddr().(*net.UDPAddr)
	target := Name{Name: "TARGET"}

	for _, tc := range []struct {
		name string
		ip   net.IP
	}{
		{name: "default source port", ip: loopback},
		{name: "alternate source IP", ip: net.IPv4(127, 0, 0, 2)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe, err := net.ListenUDP("udp4", &net.UDPAddr{IP: tc.ip})
			if err != nil {
				t.Skipf("local address %s is unavailable: %v", tc.ip, err)
			}
			probe.Close()
			standard, standardErr := net.ListenUDP("udp4", &net.UDPAddr{IP: tc.ip, Port: DefaultDatagramPort})
			if standardErr == nil {
				standard.Close()
			}
			sender := &Sender{SourceIP: tc.ip, SourceName: Name{Name: "SENDER"}}
			if err := sender.SendDirectUnique(dest.String(), target, []byte("test")); err != nil {
				t.Fatal(err)
			}
			if err := receiver.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			var data [DefaultMaxFragmentSize]byte
			n, from, err := receiver.ReadFromUDP(data[:])
			if err != nil {
				t.Fatal(err)
			}
			var datagram Datagram
			if _, err := datagram.Unmarshal(data[:n]); err != nil {
				t.Fatal(err)
			}
			if datagram.SourcePort != uint16(from.Port) {
				t.Errorf("header source port %d differs from UDP source port %d", datagram.SourcePort, from.Port)
			}
			if !datagram.SourceIP.Equal(from.IP) || !from.IP.Equal(tc.ip) {
				t.Errorf("header source IP %s, UDP source IP %s, want both %s", datagram.SourceIP, from.IP, tc.ip)
			}
			if standardErr == nil && from.Port != DefaultDatagramPort {
				t.Errorf("source port = %d, want the available standard port %d", from.Port, DefaultDatagramPort)
			}
		})
	}

	t.Run("explicit source port already in use", func(t *testing.T) {
		sender := &Sender{SourceIP: loopback, SourcePort: uint16(dest.Port), SourceName: Name{Name: "SENDER"}}
		if err := sender.SendDirectUnique(dest.String(), target, nil); err == nil {
			t.Fatal("send succeeded despite the explicitly requested source port being in use")
		}
	})

	for _, tc := range []struct {
		name string
		ip   net.IP
	}{
		{name: "unspecified source IP", ip: net.IPv4zero},
		{name: "multicast source IP", ip: net.IPv4(224, 0, 0, 1)},
		{name: "limited broadcast source IP", ip: net.IPv4bcast},
		{name: "loopback broadcast source IP", ip: net.IPv4(127, 255, 255, 255)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sender := &Sender{SourceIP: tc.ip, SourceName: Name{Name: "SENDER"}}
			if err := sender.SendDirectUnique(dest.String(), target, nil); err == nil {
				t.Fatalf("send succeeded with a non-unicast source IP %s", tc.ip)
			}
		})
	}
}
