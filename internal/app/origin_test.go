package app

import "testing"

// TestIsAllowedOrigin 跨域白名单必须校验域名边界。
// 字符串前缀匹配会把 localhost.evil.com、192.168.evil.com 当成可信来源。
func TestIsAllowedOrigin(t *testing.T) {
	allowed := []string{
		"http://localhost",
		"https://localhost:5173",
		"http://127.0.0.1:8080",
		"http://192.168.1.5",
		"http://10.0.0.1:9000",
		"http://172.16.0.1",
		"http://172.31.255.255",
		"http://[::1]:8080",
		"http://hanxi.cc",
		"https://hanxi.cc:8443",
		"https://sub.hanxi.cc",
	}
	for _, origin := range allowed {
		if !isAllowedOrigin(origin) {
			t.Errorf("origin %q should be allowed", origin)
		}
	}

	denied := []string{
		"",
		"http://localhost.evil.com",
		"http://127.0.0.1.attacker.com",
		"http://192.168.evil.com",
		"http://10.evil.com",
		"http://172.16.evil.com",
		"https://hanxi.cc.evil.com",
		"http://evil.com/hanxi.cc",
		"http://user@localhost",
		"ftp://localhost",
		"not-a-url",
		"http://172.32.0.1",
	}
	for _, origin := range denied {
		if isAllowedOrigin(origin) {
			t.Errorf("origin %q should be denied", origin)
		}
	}
}
