package app

import "testing"

func TestAllowedOriginKeepsExistingScope(t *testing.T) {
	cases := map[string]bool{
		"http://localhost:3000": true, "http://127.0.0.1:58091": true,
		"http://10.3.4.5": true, "http://172.16.3.4": true, "http://192.168.3.4": true,
		"https://hanxi.cc": true, "http://songloft.hanxi.cc:8080": true,
		"https://192.168.3.4": false, "http://172.17.3.4": false, "http://127.0.0.2": false,
		"http://localhost.example.test": false, "https://hanxi.cc.example.test": false,
		"http://user@localhost": false, "https://hanxi.cc/x": false, "https://hanxi.cc:99999": false,
	}
	for origin, want := range cases {
		if got := isAllowedOrigin(origin); got != want {
			t.Errorf("origin %q allowed=%t, want %t", origin, got, want)
		}
	}
}
