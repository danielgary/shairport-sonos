package sonos

import (
	"net"
	"syscall"
)

func configureDiscoverySocket(conn *net.UDPConn, source net.IP) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var optionErr error
	err = raw.Control(func(fd uintptr) {
		optionErr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, 4)
		if optionErr == nil && source != nil {
			var address [4]byte
			copy(address[:], source.To4())
			optionErr = syscall.SetsockoptInet4Addr(syscall.Handle(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, address)
		}
	})
	if err != nil {
		return err
	}
	return optionErr
}
