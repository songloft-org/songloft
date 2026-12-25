//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package jsplugin

import "golang.org/x/sys/unix"

func setUDPReusePort(fd int) error {
	return unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
}
