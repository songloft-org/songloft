package jsplugin

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// installBinExecutable 在插件 bin/ 目录内放一个指向系统可执行文件的符号链接。
//
// songloft.command.spawn 只接受插件 bin/ 内的程序（不开放 PATH 与绝对路径），
// 测试要跑 cat 之类的系统工具必须先「安装」到 bin/。
func installBinExecutable(t *testing.T, binDir, name string) {
	t.Helper()
	target, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s executable is unavailable: %v", name, err)
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("create bin dir: %v", err)
	}
	if err := os.Symlink(target, filepath.Join(binDir, name)); err != nil && !os.IsExist(err) {
		t.Fatalf("link %s into bin/: %v", name, err)
	}
}

func TestManagedStreamProcessStopClosesPipes(t *testing.T) {
	stdinReader, stdinWriter := io.Pipe()
	stdoutReader, stdoutWriter := io.Pipe()
	stderrReader, stderrWriter := io.Pipe()
	t.Cleanup(func() {
		_ = stdinReader.Close()
		_ = stdoutWriter.Close()
		_ = stderrWriter.Close()
	})

	process := &managedStreamProcess{
		cancel:     func() {},
		stdin:      stdinWriter,
		stdoutPipe: stdoutReader,
		stderrPipe: stderrReader,
		stdout:     make(chan []byte, 1),
		stdoutDone: make(chan struct{}),
		stderrDone: make(chan struct{}),
		waitDone:   make(chan struct{}),
		stopCh:     make(chan struct{}),
	}
	go process.readStdout(stdoutReader)
	go process.readStderr(stderrReader)
	go func() {
		<-process.stdoutDone
		<-process.stderrDone
		close(process.waitDone)
	}()

	process.stop()
	select {
	case <-process.waitDone:
	default:
		t.Fatal("stop returned before pipe readers finished")
	}
}

func TestCommandSpawnStreamsBinaryInputAndOutput(t *testing.T) {
	if _, err := exec.LookPath("cat"); err != nil {
		t.Skip("cat executable is unavailable")
	}
	h := newTestNetBridgeHandler(t)
	if err := os.MkdirAll(h.pluginDataDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Cleanup)
	installBinExecutable(t, h.binDir(), "cat")

	spawnResult, err := h.commandSpawn(`{"program":"cat"}`)
	if err != nil {
		t.Fatalf("commandSpawn: %v", err)
	}
	var spawned struct {
		ProcessID string `json:"processId"`
		PID       int    `json:"pid"`
	}
	if err := json.Unmarshal([]byte(spawnResult), &spawned); err != nil {
		t.Fatal(err)
	}
	if spawned.ProcessID == "" || spawned.PID <= 0 {
		t.Fatalf("spawn result = %#v", spawned)
	}

	input := []byte{0x00, 0x01, 0x7f, 0x80, 0xff, 's', 'o', 'n', 'g'}
	writeRequest, _ := json.Marshal(map[string]string{
		"processId": spawned.ProcessID,
		"data":      base64.StdEncoding.EncodeToString(input),
	})
	if _, err := h.commandStreamWrite(string(writeRequest)); err != nil {
		t.Fatalf("commandStreamWrite: %v", err)
	}
	if _, err := h.commandStreamCloseStdin(`{"processId":"` + spawned.ProcessID + `"}`); err != nil {
		t.Fatalf("commandStreamCloseStdin: %v", err)
	}
	readResult, err := h.commandStreamRead(`{"processId":"` + spawned.ProcessID + `"}`)
	if err != nil {
		t.Fatalf("commandStreamRead: %v", err)
	}
	var chunk struct {
		Done bool   `json:"done"`
		Data string `json:"data"`
	}
	if err := json.Unmarshal([]byte(readResult), &chunk); err != nil {
		t.Fatal(err)
	}
	if chunk.Done || base64.StdEncoding.EncodeToString(input) != chunk.Data {
		t.Fatalf("stream chunk = %#v, want round-tripped binary input", chunk)
	}
	doneResult, err := h.commandStreamRead(`{"processId":"` + spawned.ProcessID + `"}`)
	if err != nil {
		t.Fatalf("read EOF: %v", err)
	}
	if doneResult != `{"done":true}` {
		t.Fatalf("EOF result = %s", doneResult)
	}
	waitResult, err := h.commandStreamWait(`{"processId":"` + spawned.ProcessID + `"}`)
	if err != nil {
		t.Fatalf("commandStreamWait: %v", err)
	}
	var waited struct {
		ExitCode int    `json:"exitCode"`
		Stderr   string `json:"stderr"`
	}
	if err := json.Unmarshal([]byte(waitResult), &waited); err != nil {
		t.Fatal(err)
	}
	if waited.ExitCode != 0 {
		t.Fatalf("exitCode = %d, stderr = %q", waited.ExitCode, waited.Stderr)
	}
	if _, err := h.commandStreamClose(`{"processId":"` + spawned.ProcessID + `"}`); err != nil {
		t.Fatalf("commandStreamClose: %v", err)
	}
}

func TestCommandSpawnBoundsWritesAndStopsBlockedReads(t *testing.T) {
	if _, err := exec.LookPath("cat"); err != nil {
		t.Skip("cat executable is unavailable")
	}
	h := newTestNetBridgeHandler(t)
	if err := os.MkdirAll(h.pluginDataDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Cleanup)
	installBinExecutable(t, h.binDir(), "cat")

	spawnResult, err := h.commandSpawn(`{"program":"cat"}`)
	if err != nil {
		t.Fatalf("commandSpawn: %v", err)
	}
	var spawned struct {
		ProcessID string `json:"processId"`
	}
	if err := json.Unmarshal([]byte(spawnResult), &spawned); err != nil {
		t.Fatal(err)
	}
	tooLarge, _ := json.Marshal(map[string]string{
		"processId": spawned.ProcessID,
		"data":      base64.StdEncoding.EncodeToString(make([]byte, maxStreamWriteBytes+1)),
	})
	if _, err := h.commandStreamWrite(string(tooLarge)); err == nil {
		t.Fatal("oversized command stream write was accepted")
	}

	readResult := make(chan error, 1)
	go func() {
		_, readErr := h.commandStreamRead(`{"processId":"` + spawned.ProcessID + `"}`)
		readResult <- readErr
	}()
	if _, err := h.commandStreamStop(`{"processId":"` + spawned.ProcessID + `"}`); err != nil {
		t.Fatalf("commandStreamStop: %v", err)
	}
	if err := <-readResult; err != nil {
		t.Fatalf("blocked read after stop: %v", err)
	}
	if _, err := h.commandStreamClose(`{"processId":"` + spawned.ProcessID + `"}`); err != nil {
		t.Fatalf("commandStreamClose: %v", err)
	}
}
