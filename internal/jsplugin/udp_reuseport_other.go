//go:build !windows && !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package jsplugin

// setUDPReusePort 在不支持 SO_REUSEPORT 的平台上是 no-op：
// 复用端口只是尽力而为，绑定失败仍会如实报错给插件。
func setUDPReusePort(int) error { return nil }
