//go:build !windows

package sonos

import (
	"net"
	"syscall"
	"testing"
)

func TestDiscoverySelectsMulticastInterface(t *testing.T) {
	conn := discoveryTestSocket(t)
	if err := configureDiscoverySocket(conn, net.IPv4(127, 0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var address [4]byte
	var ttl int
	var optionErr error
	if err := raw.Control(func(fd uintptr) {
		address, optionErr = syscall.GetsockoptInet4Addr(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF)
		if optionErr == nil {
			ttl, optionErr = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if optionErr != nil {
		t.Fatal(optionErr)
	}
	if address != [4]byte{127, 0, 0, 1} || ttl != 4 {
		t.Fatalf("multicast source=%v TTL=%d", address, ttl)
	}
}
