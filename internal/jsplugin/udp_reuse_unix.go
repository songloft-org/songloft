//go:build !windows

package jsplugin

import "syscall"

// setUDPReuseAddress 在绑定前设置地址复用。
//
// reusePort 额外设置 SO_REUSEPORT：mDNS（5353）等场景需要与同机已有的
// avahi / Bonjour 进程共存，仅有 SO_REUSEADDR 在部分平台上不够。
func setUDPReuseAddress(c syscall.RawConn, reusePort bool) error {
	var optionErr error
	if err := c.Control(func(fd uintptr) {
		if err := syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
			optionErr = err
			return
		}
		if reusePort {
			optionErr = setUDPReusePort(int(fd))
		}
	}); err != nil {
		return err
	}
	return optionErr
}
