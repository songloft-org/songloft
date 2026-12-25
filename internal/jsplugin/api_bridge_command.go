package jsplugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"debug/elf"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"songloft/internal/httputil"
)

const (
	maxExecTimeout        = 300 * time.Second
	defaultExecTimeout    = 60 * time.Second
	maxOutputSize         = 10 << 20  // 10MB per stdout/stderr
	maxDownloadSize       = 500 << 20 // 500MB
	maxExtractFiles       = 200       // 单次解压最大文件数
	maxExtractTotalBytes  = 500 << 20 // 单次解压最大总字节数（500MB）
	maxProcessesPerPlugin = 10        // 单插件最大后台进程数
	maxStreamProcesses    = 4         // 单插件最大带管道进程数
	maxStreamWriteBytes   = 64 << 10  // 单次 stdin 写入上限
	streamChunkBytes      = 16 << 10  // stdout 分块上限
	maxStreamStderrBytes  = 64 << 10  // 单个进程保留的 stderr 尾部
	// maxStreamInflight 同时在飞的 streamRead / streamWait 调用上限。
	//
	// 这些调用会在 goroutine 里阻塞等数据，没有上限时插件并发发起几十个 read
	// 就会挂住几十个 goroutine。超出直接报错，让插件回到「单 reader」模型。
	maxStreamInflight = 8
	// maxFinishedStreamProcesses 保留的已退出流式进程数（供迟到的 read / wait 取结果）。
	maxFinishedStreamProcesses = 8
)

var binFilenameRegexp = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

type managedProcess struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
}

type managedStreamProcess struct {
	id          string
	cmd         *exec.Cmd
	cancel      context.CancelFunc
	stdin       io.WriteCloser
	stdoutPipe  io.ReadCloser
	stderrPipe  io.ReadCloser
	stdout      chan []byte
	stdoutDone  chan struct{}
	stderrDone  chan struct{}
	waitDone    chan struct{}
	stopCh      chan struct{}
	stopOnce    sync.Once
	stdinMu     sync.Mutex
	readMu      sync.Mutex
	stdinClosed bool
	stderrMu    sync.Mutex
	stderr      []byte
	exitMu      sync.Mutex
	exitCode    int
	exitErr     error
	finishedAt  time.Time
	// exited 为 true 后不再占用流式进程配额：插件忘记 close() 也不会把名额永久占住。
	exited atomic.Bool
}

func (p *managedStreamProcess) finishedTime() time.Time {
	p.exitMu.Lock()
	defer p.exitMu.Unlock()
	return p.finishedAt
}

func (p *managedStreamProcess) appendStderr(data []byte) {
	p.stderrMu.Lock()
	defer p.stderrMu.Unlock()
	if len(data) >= maxStreamStderrBytes {
		p.stderr = append(p.stderr[:0], data[len(data)-maxStreamStderrBytes:]...)
		return
	}
	if overflow := len(p.stderr) + len(data) - maxStreamStderrBytes; overflow > 0 {
		copy(p.stderr, p.stderr[overflow:])
		p.stderr = p.stderr[:len(p.stderr)-overflow]
	}
	p.stderr = append(p.stderr, data...)
}

func (p *managedStreamProcess) stderrText() string {
	p.stderrMu.Lock()
	defer p.stderrMu.Unlock()
	return string(p.stderr)
}

func (p *managedStreamProcess) closeStdin() error {
	p.stdinMu.Lock()
	defer p.stdinMu.Unlock()
	if p.stdinClosed {
		return nil
	}
	p.stdinClosed = true
	return p.stdin.Close()
}

func (p *managedStreamProcess) stop() {
	p.stopOnce.Do(func() {
		close(p.stopCh)
		p.cancel()
		_ = p.closeStdin()
		_ = p.stdoutPipe.Close()
		_ = p.stderrPipe.Close()
	})
	<-p.waitDone
}

func (h *BridgeHandler) binDir() string {
	return filepath.Join(h.dataDir, h.service.plugin.EntryPath, "bin")
}

func (h *BridgeHandler) pluginDataDir() string {
	return filepath.Join(h.dataDir, h.service.plugin.EntryPath)
}

// Cleanup 终止所有后台进程。由 JSService.Stop() 调用。
func (h *BridgeHandler) Cleanup() {
	h.cancelLocalOperations()
	h.streamProcessMu.Lock()
	h.streamProcessesClosed = true
	h.streamProcessMu.Unlock()
	h.streamProcesses.Range(func(key, value any) bool {
		process := value.(*managedStreamProcess)
		process.stop()
		h.streamProcesses.Delete(key)
		slog.Info("jsplugin: closed stream process on cleanup", "processId", key, "plugin", h.service.plugin.EntryPath)
		return true
	})
	h.processes.Range(func(key, value any) bool {
		mp := value.(*managedProcess)
		mp.cancel()
		_ = mp.cmd.Wait()
		h.processes.Delete(key)
		slog.Info("killed background process on cleanup", "name", key, "plugin", h.service.plugin.EntryPath)
		return true
	})
	h.cleanupUDPSockets()
	h.cleanupTCPSockets()
	h.cleanupHTTPServers()
	h.cleanupTranscodeStreams()
	h.cleanupHTTPStreams()
	h.cleanupResponseStreams()
	h.cleanupInboundWebSockets()
}

func (h *BridgeHandler) handleCommand(action, data string) (string, error) {
	switch action {
	case "command.exec":
		return h.commandExec(data)
	case "command.start":
		return h.commandStart(data)
	case "command.spawn":
		return h.commandSpawn(data)
	case "command.streamWrite":
		return h.commandStreamWrite(data)
	case "command.streamCloseStdin":
		return h.commandStreamCloseStdin(data)
	case "command.streamRead":
		return h.commandStreamRead(data)
	case "command.streamWait":
		return h.commandStreamWait(data)
	case "command.streamStop":
		return h.commandStreamStop(data)
	case "command.streamClose":
		return h.commandStreamClose(data)
	case "command.stop":
		return h.commandStop(data)
	case "command.isRunning":
		return h.commandIsRunning(data)
	case "command.download":
		return h.commandDownload(data)
	case "command.deleteBin":
		return h.commandDeleteBin(data)
	case "command.listBin":
		return h.commandListBin()
	case "command.exists":
		return h.commandExists(data)
	default:
		return "", fmt.Errorf("unknown command action: %s", action)
	}
}

func (h *BridgeHandler) commandSpawn(data string) (string, error) {
	var req struct {
		Program string            `json:"program"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
	}
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		return "", fmt.Errorf("commandSpawn: parse request: %w", err)
	}
	resolved, err := h.resolveSpawnProgram(req.Program)
	if err != nil {
		return "", fmt.Errorf("commandSpawn: %w", err)
	}

	h.processQuotaMu.Lock()
	defer h.processQuotaMu.Unlock()
	h.streamProcessMu.Lock()
	defer h.streamProcessMu.Unlock()
	if h.streamProcessesClosed {
		return "", fmt.Errorf("commandSpawn: bridge closed")
	}
	count := 0
	h.processes.Range(func(_, _ any) bool {
		count++
		return count < maxProcessesPerPlugin
	})
	if count >= maxProcessesPerPlugin {
		return "", fmt.Errorf("commandSpawn: max %d command processes per plugin", maxProcessesPerPlugin)
	}
	if streamCount := h.countActiveStreamProcesses(); streamCount >= maxStreamProcesses {
		return "", fmt.Errorf("commandSpawn: max %d stream processes per plugin", maxStreamProcesses)
	}
	h.pruneFinishedStreamProcesses()

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, resolved, req.Args...)
	cmd.Dir = h.pluginDataDir()
	if len(req.Env) > 0 {
		cmd.Env = append(os.Environ(), mapToEnvSlice(req.Env)...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return "", fmt.Errorf("commandSpawn: stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		_ = stdin.Close()
		return "", fmt.Errorf("commandSpawn: stdout: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		_ = stdin.Close()
		_ = stdout.Close()
		return "", fmt.Errorf("commandSpawn: stderr: %w", err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return "", fmt.Errorf("commandSpawn: start: %w", err)
	}

	id := fmt.Sprintf("cmd-stream-%d", h.streamProcessSeq.Add(1))
	process := &managedStreamProcess{
		id: id, cmd: cmd, cancel: cancel, stdin: stdin, stdoutPipe: stdout, stderrPipe: stderr,
		stdout: make(chan []byte, 1), stdoutDone: make(chan struct{}),
		stderrDone: make(chan struct{}), waitDone: make(chan struct{}), stopCh: make(chan struct{}),
	}
	h.streamProcesses.Store(id, process)
	go process.readStdout(stdout)
	go process.readStderr(stderr)
	go process.wait()

	result, _ := json.Marshal(map[string]any{"processId": id, "pid": cmd.Process.Pid})
	return string(result), nil
}

func (p *managedStreamProcess) readStdout(reader io.Reader) {
	defer close(p.stdoutDone)
	defer close(p.stdout)
	buffer := make([]byte, streamChunkBytes)
	for {
		n, err := reader.Read(buffer)
		if n > 0 {
			chunk := append([]byte(nil), buffer[:n]...)
			select {
			case p.stdout <- chunk:
			case <-p.stopCh:
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (p *managedStreamProcess) readStderr(reader io.Reader) {
	defer close(p.stderrDone)
	buffer := make([]byte, streamChunkBytes)
	for {
		n, err := reader.Read(buffer)
		if n > 0 {
			p.appendStderr(buffer[:n])
		}
		if err != nil {
			return
		}
	}
}

func (p *managedStreamProcess) wait() {
	<-p.stdoutDone
	<-p.stderrDone
	err := p.cmd.Wait()
	p.exitMu.Lock()
	p.exitErr = err
	if p.cmd.ProcessState != nil {
		p.exitCode = p.cmd.ProcessState.ExitCode()
	} else if err != nil {
		p.exitCode = -1
	}
	p.finishedAt = time.Now()
	p.exitMu.Unlock()
	p.exited.Store(true)
	close(p.waitDone)
}

// countActiveStreamProcesses 统计仍在运行的流式进程数（已退出的不占配额）。
func (h *BridgeHandler) countActiveStreamProcesses() int {
	count := 0
	h.streamProcesses.Range(func(_, value any) bool {
		if !value.(*managedStreamProcess).exited.Load() {
			count++
		}
		return count < maxStreamProcesses
	})
	return count
}

// pruneFinishedStreamProcesses 限制已退出条目的数量，避免插件从不 close() 时
// map 无限增长（每个条目还带着 stderr 尾部与 channel）。
func (h *BridgeHandler) pruneFinishedStreamProcesses() {
	type finished struct {
		id string
		at time.Time
	}
	var list []finished
	h.streamProcesses.Range(func(key, value any) bool {
		process := value.(*managedStreamProcess)
		if process.exited.Load() {
			list = append(list, finished{id: key.(string), at: process.finishedTime()})
		}
		return true
	})
	if len(list) <= maxFinishedStreamProcesses {
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].at.Before(list[j].at) })
	for _, entry := range list[:len(list)-maxFinishedStreamProcesses] {
		h.streamProcesses.Delete(entry.id)
	}
}

// acquireStreamInflight 限制同时在飞的流式读 / 等调用数。
func (h *BridgeHandler) acquireStreamInflight() error {
	if h.streamInflight.Add(1) > maxStreamInflight {
		h.streamInflight.Add(-1)
		return fmt.Errorf("command stream: too many concurrent read/wait calls (max %d)", maxStreamInflight)
	}
	return nil
}

func (h *BridgeHandler) releaseStreamInflight() { h.streamInflight.Add(-1) }

func (h *BridgeHandler) streamProcess(data string) (*managedStreamProcess, error) {
	var req struct {
		ProcessID string `json:"processId"`
	}
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		return nil, err
	}
	value, ok := h.streamProcesses.Load(req.ProcessID)
	if !ok {
		return nil, fmt.Errorf("command stream process %q not found", req.ProcessID)
	}
	return value.(*managedStreamProcess), nil
}

func (h *BridgeHandler) commandStreamWrite(data string) (string, error) {
	var req struct {
		ProcessID string `json:"processId"`
		Data      string `json:"data"`
	}
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		return "", fmt.Errorf("commandStreamWrite: %w", err)
	}
	value, ok := h.streamProcesses.Load(req.ProcessID)
	if !ok {
		return "", fmt.Errorf("command stream process %q not found", req.ProcessID)
	}
	process := value.(*managedStreamProcess)
	if len(req.Data) > base64.StdEncoding.EncodedLen(maxStreamWriteBytes) {
		return "", fmt.Errorf("commandStreamWrite: encoded chunk exceeds %d bytes", maxStreamWriteBytes)
	}
	payload, err := base64.StdEncoding.DecodeString(req.Data)
	if err != nil {
		return "", fmt.Errorf("commandStreamWrite: invalid base64 data")
	}
	if len(payload) > maxStreamWriteBytes {
		return "", fmt.Errorf("commandStreamWrite: chunk exceeds %d bytes", maxStreamWriteBytes)
	}
	process.stdinMu.Lock()
	defer process.stdinMu.Unlock()
	if process.stdinClosed {
		return "", fmt.Errorf("commandStreamWrite: stdin is closed")
	}
	for len(payload) > 0 {
		n, writeErr := process.stdin.Write(payload)
		if writeErr != nil {
			return "", fmt.Errorf("commandStreamWrite: %w", writeErr)
		}
		payload = payload[n:]
	}
	return "", nil
}

func (h *BridgeHandler) commandStreamCloseStdin(data string) (string, error) {
	process, err := h.streamProcess(data)
	if err != nil {
		return "", err
	}
	if err := process.closeStdin(); err != nil {
		return "", fmt.Errorf("commandStreamCloseStdin: %w", err)
	}
	return "", nil
}

func (h *BridgeHandler) commandStreamRead(data string) (string, error) {
	if err := h.acquireStreamInflight(); err != nil {
		return "", err
	}
	defer h.releaseStreamInflight()
	process, err := h.streamProcess(data)
	if err != nil {
		return "", err
	}
	process.readMu.Lock()
	defer process.readMu.Unlock()
	chunk, ok := <-process.stdout
	if !ok {
		return `{"done":true}`, nil
	}
	result, _ := json.Marshal(map[string]any{"done": false, "data": base64.StdEncoding.EncodeToString(chunk)})
	return string(result), nil
}

func (h *BridgeHandler) commandStreamWait(data string) (string, error) {
	if err := h.acquireStreamInflight(); err != nil {
		return "", err
	}
	defer h.releaseStreamInflight()
	process, err := h.streamProcess(data)
	if err != nil {
		return "", err
	}
	<-process.waitDone
	process.exitMu.Lock()
	exitCode, exitErr := process.exitCode, process.exitErr
	process.exitMu.Unlock()
	result, _ := json.Marshal(map[string]any{
		"exitCode": exitCode,
		"stderr":   process.stderrText(),
		"error":    exitErrString(exitErr),
	})
	return string(result), nil
}

// exitErrString 把退出错误转成可 JSON 序列化的字符串（nil → 空串）。
func exitErrString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (h *BridgeHandler) commandStreamStop(data string) (string, error) {
	process, err := h.streamProcess(data)
	if err != nil {
		return "", err
	}
	process.stop()
	return "", nil
}

func (h *BridgeHandler) commandStreamClose(data string) (string, error) {
	process, err := h.streamProcess(data)
	if err != nil {
		return "", nil
	}
	process.stop()
	h.streamProcesses.Delete(process.id)
	return "", nil
}

// --- 一次性命令执行 ---

func (h *BridgeHandler) commandExec(data string) (string, error) {
	var req struct {
		Program string            `json:"program"`
		Args    []string          `json:"args"`
		Timeout int               `json:"timeout"` // ms
		Stdin   string            `json:"stdin"`
		Env     map[string]string `json:"env"`
	}
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		return "", fmt.Errorf("commandExec: parse request: %w", err)
	}

	resolved, err := h.resolveProgram(req.Program)
	if err != nil {
		return "", fmt.Errorf("commandExec: %w", err)
	}

	timeout := defaultExecTimeout
	if req.Timeout > 0 {
		timeout = min(time.Duration(req.Timeout)*time.Millisecond, maxExecTimeout)
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, resolved, req.Args...)
	cmd.Dir = h.pluginDataDir()
	if len(req.Env) > 0 {
		cmd.Env = append(os.Environ(), mapToEnvSlice(req.Env)...)
	}
	if req.Stdin != "" {
		cmd.Stdin = strings.NewReader(req.Stdin)
	}

	stdout := &limitedBuffer{max: maxOutputSize}
	stderr := &limitedBuffer{max: maxOutputSize}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err = cmd.Run()
	exitCode := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		} else if errors.Is(err, fs.ErrNotExist) {
			if hint := checkELFInterpreter(resolved); hint != "" {
				return "", fmt.Errorf("commandExec: run: %w (%s)", err, hint)
			}
			return "", fmt.Errorf("commandExec: run: %w", err)
		} else {
			return "", fmt.Errorf("commandExec: run: %w", err)
		}
	}

	result, marshalErr := json.Marshal(struct {
		ExitCode int    `json:"exitCode"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
	}{exitCode, stdout.String(), stderr.String()})
	if marshalErr != nil {
		return "", fmt.Errorf("commandExec: marshal result: %w", marshalErr)
	}
	return string(result), nil
}

// --- 后台进程管理 ---

func (h *BridgeHandler) commandStart(data string) (string, error) {
	var req struct {
		Name    string            `json:"name"`
		Program string            `json:"program"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
	}
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		return "", fmt.Errorf("commandStart: parse request: %w", err)
	}
	if req.Name == "" {
		return "", fmt.Errorf("commandStart: name is required")
	}

	h.processQuotaMu.Lock()
	defer h.processQuotaMu.Unlock()
	if _, loaded := h.processes.Load(req.Name); loaded {
		return "", fmt.Errorf("commandStart: process %q is already running", req.Name)
	}

	// 计算当前插件的活跃进程数
	var activeCount int
	h.processes.Range(func(key, value any) bool {
		activeCount++
		return true
	})
	h.streamProcesses.Range(func(_, _ any) bool {
		activeCount++
		return true
	})
	if activeCount >= maxProcessesPerPlugin {
		return "", fmt.Errorf("commandStart: too many active processes (max %d)", maxProcessesPerPlugin)
	}

	resolved, err := h.resolveProgram(req.Program)
	if err != nil {
		return "", fmt.Errorf("commandStart: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, resolved, req.Args...)
	cmd.Dir = h.pluginDataDir()
	if len(req.Env) > 0 {
		cmd.Env = append(os.Environ(), mapToEnvSlice(req.Env)...)
	}

	if err := cmd.Start(); err != nil {
		cancel()
		if errors.Is(err, fs.ErrNotExist) {
			if hint := checkELFInterpreter(resolved); hint != "" {
				return "", fmt.Errorf("commandStart: start: %w (%s)", err, hint)
			}
		}
		return "", fmt.Errorf("commandStart: start: %w", err)
	}

	mp := &managedProcess{cmd: cmd, cancel: cancel}
	h.processes.Store(req.Name, mp)

	go func() {
		_ = cmd.Wait()
		h.processes.Delete(req.Name)
		slog.Info("background process exited", "name", req.Name, "plugin", h.service.plugin.EntryPath, "pid", cmd.Process.Pid)
	}()

	result, _ := json.Marshal(struct {
		PID int `json:"pid"`
	}{cmd.Process.Pid})
	return string(result), nil
}

func (h *BridgeHandler) commandStop(data string) (string, error) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		return "", fmt.Errorf("commandStop: parse request: %w", err)
	}

	val, ok := h.processes.Load(req.Name)
	if !ok {
		return "", fmt.Errorf("commandStop: process %q not found", req.Name)
	}

	mp := val.(*managedProcess)
	mp.cancel()
	_ = mp.cmd.Wait()
	h.processes.Delete(req.Name)
	return "", nil
}

func (h *BridgeHandler) commandIsRunning(data string) (string, error) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		return "", fmt.Errorf("commandIsRunning: parse request: %w", err)
	}

	_, ok := h.processes.Load(req.Name)
	result, _ := json.Marshal(ok)
	return string(result), nil
}

// --- 二进制文件管理 ---

func (h *BridgeHandler) commandDownload(data string) (string, error) {
	var req struct {
		URL           string `json:"url"`
		Filename      string `json:"filename"`
		Extract       string `json:"extract"`       // "tgz" | ""
		ExtractTarget string `json:"extractTarget"` // optional: only keep this file
	}
	if err := json.Unmarshal([]byte(data), &req); err != nil {
		return "", fmt.Errorf("commandDownload: parse request: %w", err)
	}
	if err := validateBinFilename(req.Filename); err != nil {
		return "", fmt.Errorf("commandDownload: %w", err)
	}
	if req.ExtractTarget != "" {
		if err := validateBinFilename(req.ExtractTarget); err != nil {
			return "", fmt.Errorf("commandDownload: invalid extractTarget: %w", err)
		}
	}

	client := httputil.NewClient(120 * time.Second)
	resp, err := client.Get(req.URL)
	if err != nil {
		return "", fmt.Errorf("commandDownload: fetch: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("commandDownload: HTTP %d", resp.StatusCode)
	}

	binDir := h.binDir()
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return "", fmt.Errorf("commandDownload: mkdir: %w", err)
	}

	destPath := filepath.Join(binDir, req.Filename)
	f, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", fmt.Errorf("commandDownload: create file: %w", err)
	}

	limited := io.LimitReader(resp.Body, maxDownloadSize+1)
	n, err := io.Copy(f, limited)
	if err != nil {
		f.Close()
		os.Remove(destPath)
		return "", fmt.Errorf("commandDownload: write: %w", err)
	}
	_ = f.Sync()
	f.Close()
	if n > maxDownloadSize {
		os.Remove(destPath)
		return "", fmt.Errorf("commandDownload: file exceeds %dMB limit", maxDownloadSize>>20)
	}

	if req.Extract == "tgz" {
		if err := h.extractTgz(destPath, binDir, req.ExtractTarget); err != nil {
			os.Remove(destPath)
			return "", fmt.Errorf("commandDownload: extract tgz: %w", err)
		}
		os.Remove(destPath)
	}

	return "", nil
}

func (h *BridgeHandler) extractTgz(tgzPath, destDir, targetName string) error {
	f, err := os.Open(tgzPath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("gzip open: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	extracted := 0
	var fileCount int
	var totalBytes int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("tar read: %w", err)
		}

		if hdr.Typeflag != tar.TypeReg {
			continue
		}

		fileCount++
		if fileCount > maxExtractFiles {
			return fmt.Errorf("tar bomb: too many files (max %d)", maxExtractFiles)
		}
		totalBytes += hdr.Size
		if totalBytes > maxExtractTotalBytes {
			return fmt.Errorf("tar bomb: total size exceeds limit (max %d bytes)", maxExtractTotalBytes)
		}

		baseName := filepath.Base(hdr.Name)
		if targetName != "" && baseName != targetName {
			continue
		}

		outPath := filepath.Join(destDir, baseName)
		out, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			return fmt.Errorf("create %s: %w", baseName, err)
		}
		if _, err := io.Copy(out, io.LimitReader(tr, maxDownloadSize)); err != nil {
			out.Close()
			os.Remove(outPath)
			return fmt.Errorf("write %s: %w", baseName, err)
		}
		_ = out.Sync()
		out.Close()
		extracted++

		if targetName != "" {
			break
		}
	}

	if targetName != "" && extracted == 0 {
		return fmt.Errorf("target %q not found in archive", targetName)
	}
	return nil
}

func (h *BridgeHandler) commandDeleteBin(data string) (string, error) {
	filename := data
	if err := validateBinFilename(filename); err != nil {
		return "", fmt.Errorf("commandDeleteBin: %w", err)
	}
	path := filepath.Join(h.binDir(), filename)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("commandDeleteBin: %w", err)
	}
	return "", nil
}

func (h *BridgeHandler) commandListBin() (string, error) {
	entries, err := os.ReadDir(h.binDir())
	if err != nil {
		if os.IsNotExist(err) {
			return "[]", nil
		}
		return "", fmt.Errorf("commandListBin: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	result, _ := json.Marshal(names)
	return string(result), nil
}

func (h *BridgeHandler) commandExists(data string) (string, error) {
	filename := data
	if err := validateBinFilename(filename); err != nil {
		return "", fmt.Errorf("commandExists: %w", err)
	}
	_, err := os.Stat(filepath.Join(h.binDir(), filename))
	result, _ := json.Marshal(err == nil)
	return string(result), nil
}

// --- 辅助函数 ---

func (h *BridgeHandler) resolveProgram(program string) (string, error) {
	if program == "" {
		return "", fmt.Errorf("invalid program name: program cannot be empty")
	}

	if filepath.IsAbs(program) {
		return resolveAbsoluteProgram(program)
	}

	if err := validateBinFilename(program); err != nil {
		return "", fmt.Errorf("invalid program name: %w", err)
	}

	binPath := filepath.Join(h.binDir(), program)
	if info, err := os.Stat(binPath); err == nil && !info.IsDir() {
		return binPath, nil
	}

	// Avoid exec.LookPath which uses faccessat2 syscall — blocked by seccomp on Termux.
	pathEnv := os.Getenv("PATH")
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" {
			dir = "."
		}
		p := filepath.Join(dir, program)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("program %q not found in plugin bin/ or system PATH", program)
}

// resolveSpawnProgram 解析流式子进程的程序路径。
//
// 与 command.exec / command.start 不同，spawn **只允许插件 bin/ 目录内的可执行文件**：
// 长驻进程 + 双向管道等于给了插件一个可以绕过 net 权限的数据通道
// （spawn("sh") / spawn("nc") 就能做任意网络操作），因此不开放 PATH 与绝对路径。
// 需要 FFmpeg 转码的插件应使用 songloft.transcode.openStream()，由宿主管理
// FFmpeg 路径、参数与并发预算。
func (h *BridgeHandler) resolveSpawnProgram(program string) (string, error) {
	if program == "" {
		return "", fmt.Errorf("invalid program name: program cannot be empty")
	}
	if err := validateBinFilename(program); err != nil {
		return "", fmt.Errorf("invalid program name: %w", err)
	}
	binPath := filepath.Join(h.binDir(), program)
	if info, err := os.Stat(binPath); err == nil && !info.IsDir() {
		return binPath, nil
	}
	return "", fmt.Errorf("program %q not found in plugin bin/ directory "+
		"(songloft.command.spawn only runs executables shipped in the plugin bin/ directory; "+
		"use songloft.transcode.openStream() for FFmpeg transcoding)", program)
}

func resolveAbsoluteProgram(program string) (string, error) {
	if strings.Contains(program, "..") {
		return "", fmt.Errorf("invalid program path: %q contains '..'", program)
	}
	if filepath.Clean(program) != program {
		return "", fmt.Errorf("invalid program path: %q is not clean (expected %q)", program, filepath.Clean(program))
	}
	info, err := os.Stat(program)
	if err != nil {
		return "", fmt.Errorf("program %q not found: %w", program, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("program %q is a directory, not a file", program)
	}
	return program, nil
}

func validateBinFilename(name string) error {
	if name == "" {
		return fmt.Errorf("filename cannot be empty")
	}
	if !binFilenameRegexp.MatchString(name) {
		return fmt.Errorf("filename %q contains invalid characters (allowed: a-zA-Z0-9._-)", name)
	}
	if strings.Contains(name, "..") {
		return fmt.Errorf("filename %q contains '..'", name)
	}
	return nil
}

func mapToEnvSlice(m map[string]string) []string {
	env := make([]string, 0, len(m))
	for k, v := range m {
		env = append(env, k+"="+v)
	}
	return env
}

// limitedBuffer 是一个有大小上限的 bytes.Buffer。
// 超过上限后静默丢弃多余数据，防止 OOM。
type limitedBuffer struct {
	buf bytes.Buffer
	max int
	mu  sync.Mutex
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := b.max - b.buf.Len()
	if remaining <= 0 {
		return len(p), nil // 静默丢弃
	}
	if len(p) > remaining {
		p = p[:remaining]
	}
	b.buf.Write(p)
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// checkELFInterpreter 检查 ELF 二进制的动态链接器是否存在。
// execve 返回 ENOENT 但文件自身存在时，通常是 PT_INTERP 指定的解释器缺失
// （如 glibc 编译的二进制在 Alpine/musl 上运行）。
func checkELFInterpreter(path string) string {
	f, err := elf.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	for _, prog := range f.Progs {
		if prog.Type != elf.PT_INTERP {
			continue
		}
		interp := make([]byte, prog.Filesz)
		if _, err := prog.ReadAt(interp, 0); err != nil {
			return ""
		}
		interpPath := strings.TrimRight(string(interp), "\x00")
		if _, err := os.Stat(interpPath); err != nil {
			return fmt.Sprintf("ELF interpreter %q not found — the binary may require glibc but this system uses musl; consider using a statically linked build", interpPath)
		}
		return ""
	}
	return ""
}
