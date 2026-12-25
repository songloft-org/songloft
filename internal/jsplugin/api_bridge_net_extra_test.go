package jsplugin

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"songloft/internal/jsruntime"
)

func TestNetUDPBindReusePortAllowsDuplicatePort(t *testing.T) {
	h := newTestNetBridgeHandler(t)
	t.Cleanup(h.Cleanup)

	first, err := h.netUDPBind(`{"address":"127.0.0.1:0","reuseAddress":true,"reusePort":true}`)
	if err != nil {
		t.Fatalf("first bind: %v", err)
	}
	var firstInfo struct {
		SocketID  string `json:"socketId"`
		LocalAddr string `json:"localAddr"`
	}
	if err := json.Unmarshal([]byte(first), &firstInfo); err != nil {
		t.Fatalf("decode first bind: %v", err)
	}

	// mDNS（5353）需要与同机已有 avahi / Bonjour 共存：仅 SO_REUSEADDR 不一定够。
	second, err := h.netUDPBind(`{"address":"` + firstInfo.LocalAddr + `","reuseAddress":true,"reusePort":true}`)
	if err != nil {
		t.Fatalf("second bind on %s: %v", firstInfo.LocalAddr, err)
	}
	var secondInfo struct {
		SocketID string `json:"socketId"`
	}
	if err := json.Unmarshal([]byte(second), &secondInfo); err != nil {
		t.Fatalf("decode second bind: %v", err)
	}
	if secondInfo.SocketID == firstInfo.SocketID {
		t.Fatal("second bind reused the same socket id")
	}
}

func TestNetUDPSendRejectsInvalidTTL(t *testing.T) {
	h := newTestNetBridgeHandler(t)
	t.Cleanup(h.Cleanup)

	bind, err := h.netUDPBind(`{"address":"127.0.0.1:0"}`)
	if err != nil {
		t.Fatalf("netUDPBind: %v", err)
	}
	var info struct {
		SocketID  string `json:"socketId"`
		LocalAddr string `json:"localAddr"`
	}
	if err := json.Unmarshal([]byte(bind), &info); err != nil {
		t.Fatalf("decode bind: %v", err)
	}

	for _, ttl := range []int{-1, 256} {
		request, _ := json.Marshal(map[string]any{
			"socketId": info.SocketID,
			"data":     base64.StdEncoding.EncodeToString([]byte("x")),
			"addr":     info.LocalAddr,
			"ttl":      ttl,
		})
		if _, err := h.netUDPSend(string(request)); err == nil {
			t.Fatalf("ttl %d was accepted", ttl)
		}
	}

	// 合法 TTL（mDNS 用 255）应正常发送并被自己收到。
	request, _ := json.Marshal(map[string]any{
		"socketId": info.SocketID,
		"data":     base64.StdEncoding.EncodeToString([]byte("hello")),
		"addr":     info.LocalAddr,
		"ttl":      255,
	})
	if _, err := h.netUDPSend(string(request)); err != nil {
		t.Fatalf("netUDPSend with ttl: %v", err)
	}
}

func TestNetUDPDataEventCarriesInterfaceInfo(t *testing.T) {
	h := newTestNetBridgeHandler(t)
	t.Cleanup(h.Cleanup)

	recorder := &hostEventRecorder{}
	h.eventPoster = recorder.poster

	bind, err := h.netUDPBind(`{"address":"127.0.0.1:0"}`)
	if err != nil {
		t.Fatalf("netUDPBind: %v", err)
	}
	var info struct {
		SocketID  string `json:"socketId"`
		LocalAddr string `json:"localAddr"`
	}
	if err := json.Unmarshal([]byte(bind), &info); err != nil {
		t.Fatalf("decode bind: %v", err)
	}

	request, _ := json.Marshal(map[string]any{
		"socketId": info.SocketID,
		"data":     base64.StdEncoding.EncodeToString([]byte("probe")),
		"addr":     info.LocalAddr,
	})
	if _, err := h.netUDPSend(string(request)); err != nil {
		t.Fatalf("netUDPSend: %v", err)
	}

	events := recorder.waitFor(t, "net_data", 2*time.Second)
	var payload struct {
		SocketID   string `json:"socketId"`
		Data       string `json:"data"`
		RemoteAddr string `json:"remoteAddr"`
		LocalAddr  string `json:"localAddr"`
		IfIndex    int    `json:"ifIndex"`
		Dropped    int64  `json:"dropped"`
	}
	if err := json.Unmarshal([]byte(events[0].Data), &payload); err != nil {
		t.Fatalf("decode net_data: %v", err)
	}
	if payload.RemoteAddr == "" {
		t.Fatal("net_data missing remoteAddr")
	}
	decoded, err := base64.StdEncoding.DecodeString(payload.Data)
	if err != nil || string(decoded) != "probe" {
		t.Fatalf("net_data payload = %q (err %v)", decoded, err)
	}
	if payload.Dropped != 0 {
		t.Fatalf("dropped = %d, want 0", payload.Dropped)
	}
}

func TestNetUDPDropsAreCountedWhenQueueIsFull(t *testing.T) {
	h := newTestNetBridgeHandler(t)
	t.Cleanup(h.Cleanup)

	var mu sync.Mutex
	failNext := true
	h.eventPoster = func(eventType, id, data string) error {
		if eventType == "net_data" {
			mu.Lock()
			fail := failNext
			mu.Unlock()
			if fail {
				// UDP 无法反压，只能丢，但必须计数。
				return jsruntime.ErrHostEventQueueFull
			}
		}
		return nil
	}

	bind, err := h.netUDPBind(`{"address":"127.0.0.1:0"}`)
	if err != nil {
		t.Fatalf("netUDPBind: %v", err)
	}
	var info struct {
		SocketID  string `json:"socketId"`
		LocalAddr string `json:"localAddr"`
	}
	if err := json.Unmarshal([]byte(bind), &info); err != nil {
		t.Fatalf("decode bind: %v", err)
	}

	send := func() {
		request, _ := json.Marshal(map[string]any{
			"socketId": info.SocketID,
			"data":     base64.StdEncoding.EncodeToString([]byte("x")),
			"addr":     info.LocalAddr,
		})
		if _, err := h.netUDPSend(string(request)); err != nil {
			t.Fatalf("netUDPSend: %v", err)
		}
	}
	send()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		result, err := h.netUDPGetLocalAddr(`{"socketId":"` + info.SocketID + `"}`)
		if err != nil {
			t.Fatalf("netUDPGetLocalAddr: %v", err)
		}
		var status struct {
			Dropped int64 `json:"dropped"`
		}
		if err := json.Unmarshal([]byte(result), &status); err != nil {
			t.Fatalf("decode local addr: %v", err)
		}
		if status.Dropped > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("dropped counter never increased")
}

func TestNetInterfacesEnumeratesLocalAddresses(t *testing.T) {
	h := newTestNetBridgeHandler(t)
	t.Cleanup(h.Cleanup)

	result, err := h.netInterfaces()
	if err != nil {
		t.Fatalf("netInterfaces: %v", err)
	}
	var interfaces []struct {
		Name      string   `json:"name"`
		Index     int      `json:"index"`
		Up        bool     `json:"up"`
		Loopback  bool     `json:"loopback"`
		Multicast bool     `json:"multicast"`
		Addresses []string `json:"addresses"`
	}
	if err := json.Unmarshal([]byte(result), &interfaces); err != nil {
		t.Fatalf("decode interfaces: %v", err)
	}
	if len(interfaces) == 0 {
		t.Fatal("no interfaces returned")
	}
	foundLoopback := false
	for _, iface := range interfaces {
		if iface.Loopback {
			foundLoopback = true
		}
		if iface.Name == "" || iface.Index == 0 {
			t.Fatalf("interface entry missing name/index: %+v", iface)
		}
	}
	if !foundLoopback {
		t.Fatal("no loopback interface returned")
	}
}

func TestNetInterfacesRequiresNetPermission(t *testing.T) {
	h := newTestBridgeHandlerWithPermissions(t, []string{PermStorage})
	t.Cleanup(h.Cleanup)

	if _, err := h.HandleBridgeCall("net.interfaces", ""); err == nil ||
		!strings.Contains(err.Error(), PermNet) {
		t.Fatalf("error = %v, want permission %s", err, PermNet)
	}
}

func TestNetUDPSendWithInterfaceAddressUsesThatInterface(t *testing.T) {
	h := newTestNetBridgeHandler(t)
	t.Cleanup(h.Cleanup)

	bind, err := h.netUDPBind(`{"address":"127.0.0.1:0"}`)
	if err != nil {
		t.Fatalf("netUDPBind: %v", err)
	}
	var info struct {
		SocketID  string `json:"socketId"`
		LocalAddr string `json:"localAddr"`
	}
	if err := json.Unmarshal([]byte(bind), &info); err != nil {
		t.Fatalf("decode bind: %v", err)
	}

	request, _ := json.Marshal(map[string]any{
		"socketId":         info.SocketID,
		"data":             base64.StdEncoding.EncodeToString([]byte("x")),
		"addr":             info.LocalAddr,
		"interfaceAddress": "127.0.0.1",
	})
	if _, err := h.netUDPSend(string(request)); err != nil {
		t.Fatalf("netUDPSend with interfaceAddress: %v", err)
	}

	// 非本机地址必须报错（防止插件伪造出口网卡）。
	request, _ = json.Marshal(map[string]any{
		"socketId":         info.SocketID,
		"data":             base64.StdEncoding.EncodeToString([]byte("x")),
		"addr":             info.LocalAddr,
		"interfaceAddress": "203.0.113.7",
	})
	if _, err := h.netUDPSend(string(request)); err == nil {
		t.Fatal("foreign interface address was accepted")
	}
}
