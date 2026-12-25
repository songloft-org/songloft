package jsplugin

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// maxHTTPServersPerPlugin 单插件可开的 HTTP 服务上限。
	maxHTTPServersPerPlugin = 2
	// defaultHTTPMaxConnections / maxHTTPMaxConnections 单个服务的并发连接上限。
	defaultHTTPMaxConnections = 8
	maxHTTPMaxConnections     = 16
	// maxHTTPRequestHeaderBytes 请求头上限（http.Server.MaxHeaderBytes）。
	maxHTTPRequestHeaderBytes = 16 << 10
	// maxHTTPRequestBodyBytes 请求体上限；超出返回 413。
	maxHTTPRequestBodyBytes = 64 << 10
	// maxHTTPWriteBytes 单次 write() 的响应体分块上限。
	maxHTTPWriteBytes = 1 << 20
	// 默认超时：空闲连接、慢客户端单次写、JS 迟迟不响应的兜底。
	defaultHTTPIdleTimeout     = 30 * time.Second
	defaultHTTPWriteTimeout    = 10 * time.Second
	defaultHTTPResponseTimeout = 30 * time.Second
	maxHTTPTimeout             = 5 * time.Minute
	httpReadHeaderTimeout      = 10 * time.Second
)

// managedHTTPServer 是一个由宿主托管的最小 HTTP/1.1 服务。
//
// 为什么不让插件在 tcpListen 上自己写 HTTP：请求解析、chunked 编码、HEAD 无 body、
// keep-alive 与慢客户端超时都是易错且重复的活儿。宿主用标准库解析请求，把
// 「请求 → 响应头 → 若干响应体分块 → 结束」暴露给 JS，插件只关心业务。
type managedHTTPServer struct {
	id              string
	h               *BridgeHandler
	listener        net.Listener
	server          *http.Server
	maxConns        int
	writeTimeout    time.Duration
	responseTimeout time.Duration
	conns           atomic.Int64
	seq             atomic.Uint64
	closed          atomic.Bool
}

// managedHTTPResponse 是一条可长期持有的 HTTP 响应。
//
// httpServe（独立端口）与 router 流式响应（/api/v1/jsplugin/{entry}/*）共用这一套
// respond/write/finish/fail：写超时、逐块 Flush、HEAD 不写 body、结束后拒绝再写
// 都只实现一次，避免两条路径的语义漂移。
type managedHTTPResponse struct {
	id           string
	w            http.ResponseWriter
	rc           *http.ResponseController
	writeTimeout time.Duration

	mu        sync.Mutex
	responded bool
	finished  bool
	done      chan struct{}
	doneOnce  sync.Once
}

func (h *BridgeHandler) handleHTTPServe(action, data string) (string, error) {
	switch action {
	case "net.httpServe":
		return h.netHTTPServe(data)
	case "net.httpServeClose":
		return h.netHTTPServeClose(data)
	case "net.httpServeRespond":
		return h.netHTTPRespond(data)
	case "net.httpServeWrite":
		return h.netHTTPWrite(data)
	case "net.httpServeEnd", "net.httpServeAbort":
		return h.netHTTPFinish(data)
	default:
		return "", fmt.Errorf("unknown http serve action: %s", action)
	}
}

func (h *BridgeHandler) netHTTPServe(data string) (string, error) {
	var params struct {
		ServerID          string `json:"serverId"`
		Address           string `json:"address"`
		MaxConnections    int    `json:"maxConnections"`
		IdleTimeoutMS     int    `json:"idleTimeoutMs"`
		WriteTimeoutMS    int    `json:"writeTimeoutMs"`
		ResponseTimeoutMS int    `json:"responseTimeoutMs"`
	}
	if err := json.Unmarshal([]byte(data), &params); err != nil {
		return "", fmt.Errorf("netHTTPServe: %w", err)
	}
	if params.ServerID == "" || len(params.ServerID) > 96 {
		return "", fmt.Errorf("netHTTPServe: invalid server id")
	}
	addr, err := net.ResolveTCPAddr("tcp4", params.Address)
	if err != nil || addr.IP == nil || addr.IP.To4() == nil {
		return "", fmt.Errorf("netHTTPServe: bind address must be a concrete IPv4 address")
	}
	if !isPluginTCPListenAddress(addr.IP) {
		return "", fmt.Errorf("netHTTPServe: bind address must be loopback, private, or link-local IPv4")
	}

	maxConns := params.MaxConnections
	if maxConns <= 0 {
		maxConns = defaultHTTPMaxConnections
	}
	if maxConns > maxHTTPMaxConnections {
		maxConns = maxHTTPMaxConnections
	}

	h.httpServerMu.Lock()
	if h.httpServersClosed {
		h.httpServerMu.Unlock()
		return "", fmt.Errorf("netHTTPServe: bridge closed")
	}
	serverCount := 0
	h.httpServers.Range(func(_, _ any) bool {
		serverCount++
		return serverCount < maxHTTPServersPerPlugin
	})
	if serverCount >= maxHTTPServersPerPlugin {
		h.httpServerMu.Unlock()
		return "", fmt.Errorf("netHTTPServe: max %d HTTP servers per plugin", maxHTTPServersPerPlugin)
	}
	if _, exists := h.httpServers.Load(params.ServerID); exists {
		h.httpServerMu.Unlock()
		return "", fmt.Errorf("netHTTPServe: server id already exists")
	}
	listener, err := net.ListenTCP("tcp4", addr)
	if err != nil {
		h.httpServerMu.Unlock()
		return "", fmt.Errorf("netHTTPServe: listen: %w", err)
	}
	entry := &managedHTTPServer{
		id:              params.ServerID,
		h:               h,
		listener:        listener,
		maxConns:        maxConns,
		writeTimeout:    clampHTTPTimeout(params.WriteTimeoutMS, defaultHTTPWriteTimeout),
		responseTimeout: clampHTTPTimeout(params.ResponseTimeoutMS, defaultHTTPResponseTimeout),
	}
	entry.server = &http.Server{
		Handler:           entry,
		ReadHeaderTimeout: httpReadHeaderTimeout,
		IdleTimeout:       clampHTTPTimeout(params.IdleTimeoutMS, defaultHTTPIdleTimeout),
		MaxHeaderBytes:    maxHTTPRequestHeaderBytes,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	h.httpServers.Store(entry.id, entry)
	h.httpServerMu.Unlock()

	go func() {
		if serveErr := entry.server.Serve(&limitedHTTPListener{Listener: listener, server: entry}); serveErr != nil &&
			!errors.Is(serveErr, http.ErrServerClosed) && !entry.closed.Load() {
			h.emitHTTPServerClose(entry, serveErr)
		}
	}()

	slog.Info("jsplugin: HTTP server started",
		"plugin", h.service.plugin.EntryPath,
		"serverId", entry.id,
		"localAddr", listener.Addr().String(),
		"maxConnections", maxConns)

	result, _ := json.Marshal(map[string]any{
		"serverId":  entry.id,
		"localAddr": listener.Addr().String(),
	})
	return string(result), nil
}

func clampHTTPTimeout(ms int, fallback time.Duration) time.Duration {
	if ms <= 0 {
		return fallback
	}
	timeout := time.Duration(ms) * time.Millisecond
	if timeout > maxHTTPTimeout {
		return maxHTTPTimeout
	}
	return timeout
}

// ServeHTTP 把每个请求转成 http_request 事件交给 JS，并等待 JS 完成响应。
func (s *managedHTTPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body []byte
	if r.Body != nil {
		data, err := io.ReadAll(io.LimitReader(r.Body, maxHTTPRequestBodyBytes+1))
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if len(data) > maxHTTPRequestBodyBytes {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		body = data
	}

	requestID := fmt.Sprintf("%s-req-%d", s.id, s.seq.Add(1))
	req := &managedHTTPResponse{
		id:           requestID,
		w:            w,
		rc:           http.NewResponseController(w),
		writeTimeout: s.writeTimeout,
		done:         make(chan struct{}),
	}
	s.h.httpRequests.Store(requestID, req)
	defer s.h.httpRequests.Delete(requestID)

	event, _ := json.Marshal(map[string]any{
		"requestId":  requestID,
		"method":     r.Method,
		"path":       r.URL.Path,
		"query":      r.URL.RawQuery,
		"headers":    flattenHTTPHeaders(r.Header),
		"remoteAddr": r.RemoteAddr,
		"body":       base64.StdEncoding.EncodeToString(body),
	})
	if err := s.h.deliverHostEvent("http_request", s.id, string(event)); err != nil {
		slog.Warn("jsplugin: HTTP request event delivery failed",
			"plugin", s.h.service.plugin.EntryPath, "serverId", s.id, "error", err)
		http.Error(w, "plugin unavailable", http.StatusServiceUnavailable)
		return
	}

	timer := time.NewTimer(s.responseTimeout)
	defer timer.Stop()
	select {
	case <-req.done:
	case <-r.Context().Done():
		// 客户端断开：停止等待，JS 后续 write 会收到「请求已结束」错误。
	case <-timer.C:
		slog.Warn("jsplugin: HTTP request timed out waiting for plugin response",
			"plugin", s.h.service.plugin.EntryPath, "serverId", s.id, "requestId", requestID,
			"path", r.URL.Path)
		req.fail(http.StatusGatewayTimeout, "plugin did not respond in time")
	}

	// 收尾必须持锁：确保没有 bridge goroutine 还在写已失效的 ResponseWriter。
	req.mu.Lock()
	req.finished = true
	req.mu.Unlock()
}

func flattenHTTPHeaders(header http.Header) map[string]string {
	flat := make(map[string]string, len(header))
	for key, values := range header {
		if len(values) == 0 {
			continue
		}
		if len(values) == 1 {
			flat[key] = values[0]
			continue
		}
		joined := values[0]
		for _, value := range values[1:] {
			joined += ", " + value
		}
		flat[key] = joined
	}
	return flat
}

// 协议错误哨兵：调用方据此区分「插件用法错误」与「客户端 I/O 失败」。
var (
	errHTTPResponseFinished     = errors.New("http serve: request already finished")
	errHTTPResponseNotResponded = errors.New("http serve: respond() must be called before write()")
)

// respond 写出状态行与响应头。只能调用一次。
func (r *managedHTTPResponse) respond(status int, headers map[string]string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished {
		return errHTTPResponseFinished
	}
	if r.responded {
		return errors.New("http serve: response headers already sent")
	}
	if status < 100 || status > 599 {
		return fmt.Errorf("http serve: invalid status %d", status)
	}
	for key, value := range headers {
		r.w.Header().Set(key, value)
	}
	r.w.WriteHeader(status)
	r.responded = true
	// 立即 flush：流式响应不等到 handler 返回，响应头必须马上发给客户端，
	// 否则会滞留在标准库缓冲里（客户端一直等不到头，音箱拉流会超时）。
	if flusher, ok := r.w.(http.Flusher); ok {
		flusher.Flush()
	}
	return nil
}

// write 写出一块响应体（标准库自动使用 chunked 传输；HEAD 请求不写 body）。
func (r *managedHTTPResponse) write(payload []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished {
		return errHTTPResponseFinished
	}
	if !r.responded {
		return errHTTPResponseNotResponded
	}
	if r.writeTimeout > 0 {
		// 慢客户端不能让写调用永久挂住：超时后插件可选择丢帧或断开该客户端。
		// 不支持 deadline 的 ResponseWriter（如测试用的 recorder）降级为不设超时。
		if err := r.rc.SetWriteDeadline(time.Now().Add(r.writeTimeout)); err != nil &&
			!errors.Is(err, http.ErrNotSupported) {
			return fmt.Errorf("http serve: set write deadline: %w", err)
		}
	}
	if _, err := r.w.Write(payload); err != nil {
		return fmt.Errorf("http serve: write: %w", err)
	}
	if flusher, ok := r.w.(http.Flusher); ok {
		flusher.Flush()
	}
	return nil
}

// finish 结束响应（end 与 abort 共用：标准库无法区分优雅结束与强制截断，
// 插件需要在 abort 前自行决定是否已经写出部分数据）。
func (r *managedHTTPResponse) finish() {
	r.mu.Lock()
	r.finished = true
	r.mu.Unlock()
	r.doneOnce.Do(func() { close(r.done) })
}

// fail 在 JS 未响应时由宿主兜底返回错误状态。
func (r *managedHTTPResponse) fail(status int, message string) {
	r.mu.Lock()
	if !r.responded && !r.finished {
		r.w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		r.w.WriteHeader(status)
		_, _ = io.WriteString(r.w, message)
		r.responded = true
	}
	r.mu.Unlock()
	r.doneOnce.Do(func() { close(r.done) })
}

// hasResponded 供兜底定时器判断是否已经写出响应头。
func (r *managedHTTPResponse) hasResponded() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.responded || r.finished
}

// seal 封口：路由层在 handler 返回前调用，持锁保证此后没有任何 bridge goroutine
// 还在写这个 ResponseWriter——net/http 在 handler 返回后会回收 writer，
// 晚到的 bridge 写入会与 finishRequest 竞争已归还 sync.Pool 的缓冲。
func (r *managedHTTPResponse) seal() {
	r.mu.Lock()
	r.finished = true
	r.mu.Unlock()
}

func (h *BridgeHandler) httpRequest(data string) (*managedHTTPResponse, error) {
	var params struct {
		RequestID string `json:"requestId"`
	}
	if err := json.Unmarshal([]byte(data), &params); err != nil {
		return nil, fmt.Errorf("http serve: %w", err)
	}
	return h.httpRequestByID(params.RequestID)
}

// httpRequestByID 按已解析的 requestId 取请求：respond / write 分支已经解析过
// params（含整块 base64），不能再解析第二遍。
func (h *BridgeHandler) httpRequestByID(id string) (*managedHTTPResponse, error) {
	value, ok := h.httpRequests.Load(id)
	if !ok {
		return nil, fmt.Errorf("http serve: request %q not found or already finished", id)
	}
	return value.(*managedHTTPResponse), nil
}

func (h *BridgeHandler) netHTTPRespond(data string) (string, error) {
	var params struct {
		RequestID string            `json:"requestId"`
		Status    int               `json:"status"`
		Headers   map[string]string `json:"headers"`
	}
	if err := json.Unmarshal([]byte(data), &params); err != nil {
		return "", fmt.Errorf("netHTTPRespond: %w", err)
	}
	req, err := h.httpRequestByID(params.RequestID)
	if err != nil {
		return "", err
	}
	if err := req.respond(params.Status, params.Headers); err != nil {
		return "", err
	}
	return "", nil
}

func (h *BridgeHandler) netHTTPWrite(data string) (string, error) {
	var params struct {
		RequestID string `json:"requestId"`
		Data      string `json:"data"`
	}
	if err := json.Unmarshal([]byte(data), &params); err != nil {
		return "", fmt.Errorf("netHTTPWrite: %w", err)
	}
	if len(params.Data) > base64.StdEncoding.EncodedLen(maxHTTPWriteBytes) {
		return "", fmt.Errorf("netHTTPWrite: chunk exceeds %d bytes", maxHTTPWriteBytes)
	}
	payload, err := base64.StdEncoding.DecodeString(params.Data)
	if err != nil {
		return "", fmt.Errorf("netHTTPWrite: invalid base64 data")
	}
	// base64 长度只能做粗筛（4/3 取整会让边界等长），精确上限按解码后的字节数判定。
	if len(payload) > maxHTTPWriteBytes {
		return "", fmt.Errorf("netHTTPWrite: chunk exceeds %d bytes", maxHTTPWriteBytes)
	}
	req, err := h.httpRequestByID(params.RequestID)
	if err != nil {
		return "", err
	}
	if err := req.write(payload); err != nil {
		return "", err
	}
	return "", nil
}

func (h *BridgeHandler) netHTTPFinish(data string) (string, error) {
	req, err := h.httpRequest(data)
	if err != nil {
		return "", err
	}
	req.finish()
	return "", nil
}

func (h *BridgeHandler) netHTTPServeClose(data string) (string, error) {
	var params struct {
		ServerID string `json:"serverId"`
	}
	if err := json.Unmarshal([]byte(data), &params); err != nil {
		return "", fmt.Errorf("netHTTPServeClose: %w", err)
	}
	value, ok := h.httpServers.LoadAndDelete(params.ServerID)
	if !ok {
		return "", nil
	}
	entry := value.(*managedHTTPServer)
	entry.close()
	slog.Info("jsplugin: HTTP server closed",
		"plugin", h.service.plugin.EntryPath, "serverId", entry.id)
	return "", nil
}

func (s *managedHTTPServer) close() {
	s.closed.Store(true)
	// Close 立即关闭 listener 与所有连接；Handler 的 r.Context() 会取消。
	_ = s.server.Close()
}

func (h *BridgeHandler) emitHTTPServerClose(entry *managedHTTPServer, cause error) {
	h.httpServers.Delete(entry.id)
	message, _ := json.Marshal(map[string]any{"error": cause.Error()})
	if err := h.deliverHostEvent("http_serve_close", entry.id, string(message)); err != nil {
		slog.Debug("jsplugin: HTTP server close event push failed",
			"plugin", h.service.plugin.EntryPath, "serverId", entry.id, "error", err)
	}
}

func (h *BridgeHandler) cleanupHTTPServers() {
	h.httpServerMu.Lock()
	h.httpServersClosed = true
	h.httpServerMu.Unlock()

	h.httpServers.Range(func(key, value any) bool {
		entry := value.(*managedHTTPServer)
		h.httpServers.Delete(key)
		entry.close()
		slog.Info("jsplugin: closed HTTP server on cleanup",
			"plugin", h.service.plugin.EntryPath, "serverId", entry.id)
		return true
	})

	// 结束仍在等待 JS 响应的请求，避免 Handler goroutine 挂住。
	h.httpRequests.Range(func(key, value any) bool {
		value.(*managedHTTPResponse).finish()
		h.httpRequests.Delete(key)
		return true
	})
}

// limitedHTTPListener 限制并发连接数，超限直接关闭连接并通知插件。
type limitedHTTPListener struct {
	net.Listener
	server *managedHTTPServer
}

func (l *limitedHTTPListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.server.conns.Add(1) > int64(l.server.maxConns) {
			l.server.conns.Add(-1)
			remote := conn.RemoteAddr().String()
			_ = conn.Close()
			slog.Warn("jsplugin: HTTP connection rejected, connection limit reached",
				"plugin", l.server.h.service.plugin.EntryPath,
				"serverId", l.server.id, "remoteAddr", remote, "limit", l.server.maxConns)
			event, _ := json.Marshal(map[string]any{
				"serverId":   l.server.id,
				"remoteAddr": remote,
				"reason":     "connection limit reached",
				"limit":      l.server.maxConns,
			})
			_ = l.server.h.deliverHostEvent("http_conn_rejected", l.server.id, string(event))
			continue
		}
		return &countedHTTPConn{Conn: conn, server: l.server}, nil
	}
}

type countedHTTPConn struct {
	net.Conn
	server *managedHTTPServer
	once   sync.Once
}

func (c *countedHTTPConn) Close() error {
	c.once.Do(func() { c.server.conns.Add(-1) })
	return c.Conn.Close()
}

// 确保 managedHTTPServer 满足 http.Handler。
var _ http.Handler = (*managedHTTPServer)(nil)
