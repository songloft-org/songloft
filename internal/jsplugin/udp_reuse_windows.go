//go:build windows

package jsplugin

import "syscall"

// setUDPReuseAddress 在绑定前设置地址复用。
// Windows 没有 SO_REUSEPORT，reusePort 被忽略（SO_REUSEADDR 语义已覆盖组播场景）。
func setUDPReuseAddress(c syscall.RawConn, _ bool) error {
	var optionErr error
	if err := c.Control(func(fd uintptr) {
		optionErr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
	}); err != nil {
		return err
	}
	return optionErr
}
