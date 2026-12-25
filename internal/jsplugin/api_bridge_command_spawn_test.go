package jsplugin

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCommandSpawnOnlyAcceptsPluginBinPrograms(t *testing.T) {
	h := newTestNetBridgeHandler(t)
	t.Cleanup(h.Cleanup)

	// PATH 里的程序与绝对路径都必须被拒绝：长驻进程 + 双向管道等于绕过 net 权限的数据通道。
	for _, program := range []string{"cat", "/bin/cat", "sh", "../cat"} {
		request, _ := json.Marshal(map[string]string{"program": program})
		if _, err := h.commandSpawn(string(request)); err == nil {
			t.Fatalf("spawn(%q) was accepted outside plugin bin/", program)
		}
	}

	installBinExecutable(t, h.binDir(), "cat")
	request, _ := json.Marshal(map[string]string{"program": "cat"})
	result, err := h.commandSpawn(string(request))
	if err != nil {
		t.Fatalf("spawn from bin/: %v", err)
	}
	var spawned struct {
		ProcessID string `json:"processId"`
	}
	if err := json.Unmarshal([]byte(result), &spawned); err != nil {
		t.Fatalf("decode spawn result: %v", err)
	}
	if _, err := h.commandStreamClose(`{"processId":"` + spawned.ProcessID + `"}`); err != nil {
		t.Fatalf("commandStreamClose: %v", err)
	}
}

func TestFinishedStreamProcessesDoNotConsumeQuota(t *testing.T) {
	h := newTestNetBridgeHandler(t)
	t.Cleanup(h.Cleanup)
	installBinExecutable(t, h.binDir(), "cat")

	// 先跑满 maxStreamProcesses 个并让它们自然退出。
	for i := 0; i < maxStreamProcesses; i++ {
		result, err := h.commandSpawn(`{"program":"cat"}`)
		if err != nil {
			t.Fatalf("spawn %d: %v", i, err)
		}
		var spawned struct {
			ProcessID string `json:"processId"`
		}
		if err := json.Unmarshal([]byte(result), &spawned); err != nil {
			t.Fatalf("decode spawn result: %v", err)
		}
		if _, err := h.commandStreamCloseStdin(`{"processId":"` + spawned.ProcessID + `"}`); err != nil {
			t.Fatalf("closeStdin: %v", err)
		}
		if _, err := h.commandStreamWait(`{"processId":"` + spawned.ProcessID + `"}`); err != nil {
			t.Fatalf("wait: %v", err)
		}
		// 故意不调 close()：已退出的进程不应继续占用名额。
	}

	// 已退出的进程不占配额：仍可再启动 maxStreamProcesses 个。
	for i := 0; i < maxStreamProcesses; i++ {
		if _, err := h.commandSpawn(`{"program":"cat"}`); err != nil {
			t.Fatalf("spawn after exit %d: %v", i, err)
		}
	}
	if _, err := h.commandSpawn(`{"program":"cat"}`); err == nil {
		t.Fatal("spawn beyond maxStreamProcesses was accepted")
	}
}

func TestStreamReadInflightIsBounded(t *testing.T) {
	h := newTestNetBridgeHandler(t)
	t.Cleanup(h.Cleanup)
	installBinExecutable(t, h.binDir(), "cat")

	result, err := h.commandSpawn(`{"program":"cat"}`)
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	var spawned struct {
		ProcessID string `json:"processId"`
	}
	if err := json.Unmarshal([]byte(result), &spawned); err != nil {
		t.Fatalf("decode spawn result: %v", err)
	}

	// cat 不产出数据也不关 stdin：read 会一直阻塞。
	var wg sync.WaitGroup
	for i := 0; i < maxStreamInflight; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = h.commandStreamRead(`{"processId":"` + spawned.ProcessID + `"}`)
		}()
	}
	// 等在飞调用真正挂上去。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h.streamInflight.Load() >= maxStreamInflight {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// 超限的调用必须立即报错，而不是继续堆 goroutine。
	_, err = h.commandStreamRead(`{"processId":"` + spawned.ProcessID + `"}`)
	if err == nil {
		t.Fatal("read beyond inflight limit was accepted")
	}
	if !strings.Contains(err.Error(), "too many concurrent") {
		t.Fatalf("error = %v, want inflight limit error", err)
	}

	if _, err := h.commandStreamStop(`{"processId":"` + spawned.ProcessID + `"}`); err != nil {
		t.Fatalf("commandStreamStop: %v", err)
	}
	wg.Wait()
}

func TestStreamWaitResultIncludesError(t *testing.T) {
	h := newTestNetBridgeHandler(t)
	t.Cleanup(h.Cleanup)
	installBinExecutable(t, h.binDir(), "cat")

	result, err := h.commandSpawn(`{"program":"cat"}`)
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	var spawned struct {
		ProcessID string `json:"processId"`
	}
	if err := json.Unmarshal([]byte(result), &spawned); err != nil {
		t.Fatalf("decode spawn result: %v", err)
	}
	if _, err := h.commandStreamCloseStdin(`{"processId":"` + spawned.ProcessID + `"}`); err != nil {
		t.Fatalf("closeStdin: %v", err)
	}
	waitResult, err := h.commandStreamWait(`{"processId":"` + spawned.ProcessID + `"}`)
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	var waited struct {
		ExitCode int    `json:"exitCode"`
		Stderr   string `json:"stderr"`
		Error    string `json:"error"`
	}
	if err := json.Unmarshal([]byte(waitResult), &waited); err != nil {
		t.Fatalf("decode wait result: %v", err)
	}
	if waited.ExitCode != 0 || waited.Error != "" {
		t.Fatalf("wait result = %+v, want clean exit", waited)
	}
}

func TestStreamWriteRejectsOversizedChunk(t *testing.T) {
	h := newTestNetBridgeHandler(t)
	t.Cleanup(h.Cleanup)
	installBinExecutable(t, h.binDir(), "cat")

	result, err := h.commandSpawn(`{"program":"cat"}`)
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	var spawned struct {
		ProcessID string `json:"processId"`
	}
	if err := json.Unmarshal([]byte(result), &spawned); err != nil {
		t.Fatalf("decode spawn result: %v", err)
	}

	request, _ := json.Marshal(map[string]string{
		"processId": spawned.ProcessID,
		"data":      base64.StdEncoding.EncodeToString(make([]byte, maxStreamWriteBytes+1)),
	})
	if _, err := h.commandStreamWrite(string(request)); err == nil {
		t.Fatal("oversized stdin write was accepted")
	}
}

func TestSpawnRejectsBinTraversal(t *testing.T) {
	h := newTestNetBridgeHandler(t)
	t.Cleanup(h.Cleanup)

	if err := os.MkdirAll(h.binDir(), 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	outside := filepath.Join(h.pluginDataDir(), "outside")
	if err := os.WriteFile(outside, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write outside binary: %v", err)
	}
	for _, program := range []string{"../outside", "..%2Foutside", "sub/cat"} {
		request, _ := json.Marshal(map[string]string{"program": program})
		if _, err := h.commandSpawn(string(request)); err == nil {
			t.Fatalf("spawn(%q) escaped bin/", program)
		}
	}
}
