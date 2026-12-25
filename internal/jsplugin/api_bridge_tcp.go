package jsplugin

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// tcpReadBufferSize 单次读取上限。
	//
	// 刻意取 16 KiB（与转码 / 命令流分块对齐）而不是 64 KiB：宿主事件队列有界，
	// 队列里堆积的是 base64 后的整块数据，块越大背压生效前占用的内存越多。
	// 128kbps 音频每秒约 1 个分块，事件开销可以忽略。
	tcpReadBufferSize        = 16 << 10
	tcpDialTimeoutDefault    = 10 * time.Second
	tcpDialTimeoutMax        = 60 * time.Second
	maxTCPListenersPerPlugin = 4
	// maxTCPSendBytes 单次 send() 的 payload 上限，防止插件一次性把巨型缓冲塞过桥。
	maxTCPSendBytes    = 1 << 20
	maxTCPWriteTimeout = 60 * time.Second
	// tcpOutboundReadStartDelay 出站连接等插件注册 onData 的兜底上限。只 send
	// 不注册 onData 的插件靠它开始读，否则对端会被 TCP 流控阻塞。
	tcpOutboundReadStartDelay = time.Second
)

// managedTCPSocket 跟踪插件发起或接受的 TCP 连接。
type managedTCPSocket struct {
	id        string
	conn      net.Conn
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	sendMu    sync.Mutex
	closeMu   sync.Once
	startRead sync.Once
	// startReadTimer 出站连接的兜底启动定时器，onData 注册或关闭时提前停掉。
	startReadTimer *time.Timer
	parent         *managedTCPListener
	// dropped 记录因无法投递而丢弃的入站字节数，随 tcp_close 事件告知插件。
	dropped atomic.Int64
}

type managedTCPListener struct {
	id       string
	listener net.Listener
	done     chan struct{}
	closed   chan struct{}
	closeMu  sync.Once
	sockets  sync.Map // map[socketID]struct{}
	// rejected 记录因连接配额已满而被拒绝的连接数。
	rejected atomic.Int64
}

func (h *BridgeHandler) handleTCP(action, data string) (string, error) {
	switch action {
	case "net.tcpConnect":
		return h.netTCPConnect(data)
	case "net.tcpListen":
		return h.netTCPListen(data)
	case "net.tcpListenClose":
		return h.netTCPListenClose(data)
	case "net.tcpStartRead":
		return h.netTCPStartRead(data)
	case "net.tcpSend":
		return h.netTCPSend(data)
	case "net.tcpClose":
		return h.netTCPClose(data)
	default:
		return "", fmt.Errorf("unknown tcp action: %s", action)
	}
}

// countTCPSockets 统计已占用的连接名额（拨号中 + 已连接）。
func (h *BridgeHandler) countTCPSockets() int {
	count := len(h.tcpDials)
	h.tcpSockets.Range(func(_, _ any) bool {
		count++
		return count < maxSocketsPerPlugin
	})
	return count
}

func (h *BridgeHandler) netTCPConnect(data string) (string, error) {
	var params struct {
		Host    string `json:"host"`
		Port    int    `json:"port"`
		Timeout int    `json:"timeout"` // 毫秒，0 表示默认
	}
	if err := json.Unmarshal([]byte(data), &params); err != nil {
		return "", fmt.Errorf("netTCPConnect: %w", err)
	}
	if params.Host == "" || params.Port <= 0 || params.Port > 65535 {
		return "", fmt.Errorf("netTCPConnect: invalid host/port %q:%d", params.Host, params.Port)
	}

	timeout := tcpDialTimeoutDefault
	if params.Timeout > 0 {
		timeout = time.Duration(min(params.Timeout, int(tcpDialTimeoutMax/time.Millisecond))) * time.Millisecond
	}

	// 先占用独立的 TCP 配额，DNS 与拨号期间不阻塞其他连接或清理。
	h.tcpQuotaMu.Lock()
	if h.tcpClosed {
		h.tcpQuotaMu.Unlock()
		return "", fmt.Errorf("netTCPConnect: bridge closed")
	}
	if count := h.countTCPSockets(); count >= maxSocketsPerPlugin {
		h.tcpQuotaMu.Unlock()
		return "", fmt.Errorf("netTCPConnect: max %d sockets per plugin", maxSocketsPerPlugin)
	}
	dialCtx, cancelDial := context.WithTimeout(context.Background(), timeout)
	defer cancelDial()
	id := h.socketIDSeq.Add(1)
	if h.tcpDials == nil {
		h.tcpDials = make(map[uint64]context.CancelFunc)
	}
	h.tcpDials[id] = cancelDial
	h.tcpQuotaMu.Unlock()

	addr := net.JoinHostPort(params.Host, fmt.Sprintf("%d", params.Port))
	conn, err := h.service.jsManager.PluginNetwork().DialContext(dialCtx, "tcp", addr)
	h.tcpQuotaMu.Lock()
	delete(h.tcpDials, id)
	if err != nil {
		h.tcpQuotaMu.Unlock()
		return "", fmt.Errorf("netTCPConnect: %w", err)
	}
	if h.tcpClosed {
		h.tcpQuotaMu.Unlock()
		_ = conn.Close()
		return "", fmt.Errorf("netTCPConnect: bridge closed")
	}

	socketID := fmt.Sprintf("tcp-%d", id)
	ctx, cancel := context.WithCancel(context.Background())

	sock := &managedTCPSocket{
		id:     socketID,
		conn:   conn,
		ctx:    ctx,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	// 出站连接等插件注册 onData 再开始读：connect 到 onData 之间隔着一次 bridge
	// 往返，抢跑会丢掉这段时间到达的数据。兜底延迟启动，兼容只 send 不注册
	// onData 的插件（否则对端会被 TCP 流控阻塞）。定时器必须在发布到共享表之前
	// 挂好：closeTCPSocket / netTCPStartRead 无锁读这个字段。
	sock.startReadTimer = time.AfterFunc(tcpOutboundReadStartDelay, func() {
		sock.startRead.Do(func() { go h.tcpReadLoop(sock.ctx, sock) })
	})
	h.tcpSockets.Store(socketID, sock)
	h.tcpQuotaMu.Unlock()

	slog.Info("jsplugin: TCP socket connected",
		"plugin", h.service.plugin.EntryPath,
		"socketId", socketID,
		"remoteAddr", conn.RemoteAddr().String())

	result, _ := json.Marshal(map[string]string{
		"socketId":   socketID,
		"localAddr":  conn.LocalAddr().String(),
		"remoteAddr": conn.RemoteAddr().String(),
	})
	return string(result), nil
}

func (h *BridgeHandler) netTCPListen(data string) (string, error) {
	var params struct {
		ListenerID string `json:"listenerId"`
		Address    string `json:"address"`
	}
	if err := json.Unmarshal([]byte(data), &params); err != nil {
		return "", fmt.Errorf("netTCPListen: %w", err)
	}
	if params.ListenerID == "" || len(params.ListenerID) > 96 {
		return "", fmt.Errorf("netTCPListen: invalid listener id")
	}
	addr, err := net.ResolveTCPAddr("tcp4", params.Address)
	if err != nil || addr.IP == nil || addr.IP.To4() == nil {
		return "", fmt.Errorf("netTCPListen: bind address must be a concrete IPv4 address")
	}
	if !isPluginTCPListenAddress(addr.IP) {
		return "", fmt.Errorf("netTCPListen: bind address must be loopback, private, or link-local IPv4")
	}

	// listener 单独计配额：一个监听端口本身不占连接名额，否则多服务插件
	// （例如同时跑 DLNA 与妙播）会被 listener 挤掉可用连接。
	h.tcpQuotaMu.Lock()
	if h.tcpClosed {
		h.tcpQuotaMu.Unlock()
		return "", fmt.Errorf("netTCPListen: bridge closed")
	}
	listenerCount := 0
	h.tcpListeners.Range(func(_, _ any) bool {
		listenerCount++
		return listenerCount < maxTCPListenersPerPlugin
	})
	if listenerCount >= maxTCPListenersPerPlugin {
		h.tcpQuotaMu.Unlock()
		return "", fmt.Errorf("netTCPListen: max %d TCP listeners per plugin", maxTCPListenersPerPlugin)
	}
	if _, exists := h.tcpListeners.Load(params.ListenerID); exists {
		h.tcpQuotaMu.Unlock()
		return "", fmt.Errorf("netTCPListen: listener id already exists")
	}
	listener, err := net.ListenTCP("tcp4", addr)
	if err != nil {
		h.tcpQuotaMu.Unlock()
		return "", fmt.Errorf("netTCPListen: listen: %w", err)
	}
	entry := &managedTCPListener{
		id: params.ListenerID, listener: listener,
		done: make(chan struct{}), closed: make(chan struct{}),
	}
	h.tcpListeners.Store(entry.id, entry)
	h.tcpQuotaMu.Unlock()

	go h.tcpAcceptLoop(entry)
	result, _ := json.Marshal(map[string]string{
		"listenerId": entry.id,
		"localAddr":  entry.listener.Addr().String(),
	})
	return string(result), nil
}

func isPluginTCPListenAddress(ip net.IP) bool {
	ip = ip.To4()
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

func (h *BridgeHandler) tcpAcceptLoop(entry *managedTCPListener) {
	defer close(entry.done)
	for {
		conn, err := entry.listener.Accept()
		if err != nil {
			select {
			case <-entry.closed:
				return
			default:
			}
			h.emitTCPListenerClose(entry, err)
			return
		}

		h.tcpQuotaMu.Lock()
		full := h.tcpClosed || h.countTCPSockets() >= maxSocketsPerPlugin
		var id string
		var sock *managedTCPSocket
		if !full {
			id = fmt.Sprintf("tcp-%d", h.socketIDSeq.Add(1))
			ctx, cancel := context.WithCancel(context.Background())
			sock = &managedTCPSocket{id: id, conn: conn, ctx: ctx, cancel: cancel, done: make(chan struct{}), parent: entry}
			h.tcpSockets.Store(id, sock)
			entry.sockets.Store(id, struct{}{})
		}
		h.tcpQuotaMu.Unlock()

		if full {
			// 连接配额已满：告知插件（否则插件只能看到音箱连不上，无法给出可诊断提示），
			// 事件本身不重试——accept 循环不能被慢插件堵住。
			rejected := entry.rejected.Add(1)
			event, _ := json.Marshal(map[string]any{
				"listenerId": entry.id,
				"remoteAddr": conn.RemoteAddr().String(),
				"reason":     "connection limit reached",
				"limit":      maxSocketsPerPlugin,
				"rejected":   rejected,
			})
			if err := h.deliverHostEvent("tcp_accept_rejected", entry.id, string(event)); err != nil {
				slog.Debug("jsplugin: TCP accept rejected event push failed",
					"plugin", h.service.plugin.EntryPath, "listenerId", entry.id, "error", err)
			}
			slog.Warn("jsplugin: TCP connection rejected, socket limit reached",
				"plugin", h.service.plugin.EntryPath,
				"listenerId", entry.id,
				"remoteAddr", conn.RemoteAddr().String(),
				"limit", maxSocketsPerPlugin)
			_ = conn.Close()
			continue
		}

		event, _ := json.Marshal(map[string]string{
			"socketId":   id,
			"localAddr":  conn.LocalAddr().String(),
			"remoteAddr": conn.RemoteAddr().String(),
		})
		if !h.deliverWithStallBudget(context.Background(), entry.closed, "tcp_accept", entry.id, string(event)) {
			slog.Debug("jsplugin: TCP accept event push failed",
				"plugin", h.service.plugin.EntryPath, "listenerId", entry.id)
			h.closeTCPSocket(sock)
			continue
		}
	}
}

func (h *BridgeHandler) emitTCPListenerClose(entry *managedTCPListener, cause error) {
	h.tcpListeners.CompareAndDelete(entry.id, entry)
	entry.closeMu.Do(func() {
		close(entry.closed)
		_ = entry.listener.Close()
	})
	message, _ := json.Marshal(map[string]any{
		"error":    cause.Error(),
		"rejected": entry.rejected.Load(),
	})
	if err := h.deliverHostEvent("tcp_listen_close", entry.id, string(message)); err != nil {
		slog.Debug("jsplugin: TCP listener close event push failed",
			"plugin", h.service.plugin.EntryPath, "listenerId", entry.id, "error", err)
	}
	entry.sockets.Range(func(key, _ any) bool {
		if value, exists := h.tcpSockets.Load(key); exists {
			h.closeTCPSocket(value.(*managedTCPSocket))
		}
		return true
	})
}

func (h *BridgeHandler) netTCPListenClose(data string) (string, error) {
	var params struct {
		ListenerID string `json:"listenerId"`
	}
	if err := json.Unmarshal([]byte(data), &params); err != nil {
		return "", fmt.Errorf("netTCPListenClose: %w", err)
	}
	value, ok := h.tcpListeners.LoadAndDelete(params.ListenerID)
	if !ok {
		return "", nil
	}
	entry := value.(*managedTCPListener)
	entry.closeMu.Do(func() {
		close(entry.closed)
		_ = entry.listener.Close()
	})
	<-entry.done
	entry.sockets.Range(func(key, _ any) bool {
		if value, exists := h.tcpSockets.Load(key); exists {
			h.closeTCPSocket(value.(*managedTCPSocket))
		}
		return true
	})
	return "", nil
}

func (h *BridgeHandler) netTCPStartRead(data string) (string, error) {
	var params struct {
		SocketID string `json:"socketId"`
	}
	if err := json.Unmarshal([]byte(data), &params); err != nil {
		return "", fmt.Errorf("netTCPStartRead: %w", err)
	}
	value, ok := h.tcpSockets.Load(params.SocketID)
	if !ok {
		return "", fmt.Errorf("netTCPStartRead: socket %q not found", params.SocketID)
	}
	sock := value.(*managedTCPSocket)
	if sock.startReadTimer != nil {
		sock.startReadTimer.Stop()
	}
	sock.startRead.Do(func() {
		go h.tcpReadLoop(sock.ctx, sock)
	})
	return "", nil
}

func (h *BridgeHandler) tcpReadLoop(ctx context.Context, sock *managedTCPSocket) {
	defer close(sock.done)
	defer sock.conn.Close()

	entryPath := h.service.plugin.EntryPath
	reader := bufio.NewReader(sock.conn)
	buf := make([]byte, tcpReadBufferSize)

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		n, err := reader.Read(buf)
		if n > 0 {
			// base64 编码原始字节：TCP 是字节流，一次 Read 可能在多字节 UTF-8
			// 字符中间截断，直接转 string 会被 json.Marshal 替换为 U+FFFD 而永久
			// 损坏。编码字节可安全穿过 JSON/JS 字符串，插件 atob 后跨 chunk 拼接。
			event := &TcpDataEvent{
				SocketID: sock.id,
				Data:     base64.StdEncoding.EncodeToString(buf[:n]),
			}
			eventJSON, mErr := json.Marshal(event)
			switch {
			case mErr != nil:
				sock.dropped.Add(int64(n))
				slog.Warn("jsplugin: TCP event marshal failed",
					"plugin", entryPath, "socketId", sock.id, "error", mErr)
			case !h.deliverWithStallBudget(ctx, nil, "tcp_data", sock.id, string(eventJSON)):
				// 事件队列持续满（JS 消费不过来）或运行时不可用：停止读取让 TCP
				// 接收窗口反压上游；超出预算后放弃，丢弃的字节数随 tcp_close 上报。
				sock.dropped.Add(int64(n))
				slog.Warn("jsplugin: TCP data delivery stalled, closing socket",
					"plugin", entryPath, "socketId", sock.id, "dropped", sock.dropped.Load())
				if ctx.Err() == nil {
					h.emitTCPClose(sock)
				}
				return
			}
		}
		if err != nil {
			// 主动 close（ctx 取消）时静默退出，不推送 close 事件。
			if ctx.Err() != nil {
				return
			}
			// 对端关闭或读错误：通知 JS 并清理。
			h.emitTCPClose(sock)
			return
		}
	}
}

// emitTCPClose 推送 tcp_close 事件并从跟踪表移除，保证只触发一次。
func (h *BridgeHandler) emitTCPClose(sock *managedTCPSocket) {
	sock.closeMu.Do(func() {
		h.tcpSockets.Delete(sock.id)
		if sock.parent != nil {
			sock.parent.sockets.Delete(sock.id)
		}
		event := &TcpCloseEvent{SocketID: sock.id, Dropped: sock.dropped.Load()}
		eventJSON, err := json.Marshal(event)
		if err != nil {
			return
		}
		if err := h.deliverHostEvent("tcp_close", sock.id, string(eventJSON)); err != nil {
			slog.Debug("jsplugin: TCP close host event push failed",
				"plugin", h.service.plugin.EntryPath, "socketId", sock.id, "error", err)
		}
	})
}

func (h *BridgeHandler) netTCPSend(data string) (string, error) {
	var params struct {
		SocketID     string `json:"socketId"`
		Data         string `json:"data"`
		WriteTimeout int    `json:"writeTimeout"` // 毫秒，0 表示不设写超时
	}
	if err := json.Unmarshal([]byte(data), &params); err != nil {
		return "", fmt.Errorf("netTCPSend: %w", err)
	}

	val, ok := h.tcpSockets.Load(params.SocketID)
	if !ok {
		return "", fmt.Errorf("netTCPSend: socket %q not found", params.SocketID)
	}
	sock := val.(*managedTCPSocket)

	if len(params.Data) > base64.StdEncoding.EncodedLen(maxTCPSendBytes) {
		return "", fmt.Errorf("netTCPSend: chunk exceeds %d bytes", maxTCPSendBytes)
	}
	// 与 UDP 对齐：JS 侧 btoa 编码后传入；非 base64 时容错当原始字符串。
	payload, decErr := base64.StdEncoding.DecodeString(params.Data)
	if decErr != nil {
		payload = []byte(params.Data)
	}
	if len(payload) > maxTCPSendBytes {
		return "", fmt.Errorf("netTCPSend: chunk exceeds %d bytes", maxTCPSendBytes)
	}

	// 慢客户端会让 Write 一直挂在满的发送缓冲上。写超时让插件能放弃慢连接
	// （fanout 场景必须能丢慢客户端，否则一个卡住的音箱会拖住整条流）。
	writeTimeout := time.Duration(params.WriteTimeout) * time.Millisecond
	if writeTimeout > maxTCPWriteTimeout {
		writeTimeout = maxTCPWriteTimeout
	}

	sock.sendMu.Lock()
	defer sock.sendMu.Unlock()
	if writeTimeout > 0 {
		if err := sock.conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
			return "", fmt.Errorf("netTCPSend: set write deadline: %w", err)
		}
		defer func() { _ = sock.conn.SetWriteDeadline(time.Time{}) }()
	}
	if _, err := sock.conn.Write(payload); err != nil {
		return "", fmt.Errorf("netTCPSend: %w", err)
	}
	return "", nil
}

func (h *BridgeHandler) netTCPClose(data string) (string, error) {
	var params struct {
		SocketID string `json:"socketId"`
	}
	if err := json.Unmarshal([]byte(data), &params); err != nil {
		return "", fmt.Errorf("netTCPClose: %w", err)
	}

	val, ok := h.tcpSockets.LoadAndDelete(params.SocketID)
	if !ok {
		return "", nil
	}
	sock := val.(*managedTCPSocket)
	h.closeTCPSocket(sock)

	slog.Info("jsplugin: TCP socket closed",
		"plugin", h.service.plugin.EntryPath,
		"socketId", params.SocketID)
	return "", nil
}

func (h *BridgeHandler) closeTCPSocket(sock *managedTCPSocket) {
	// Mark the connection closed before closing the descriptor so the reader
	// does not report an intentional close as a remote disconnect.
	sock.closeMu.Do(func() {
		h.tcpSockets.Delete(sock.id)
		if sock.parent != nil {
			sock.parent.sockets.Delete(sock.id)
		}
	})
	sock.cancel()
	_ = sock.conn.Close()
	if sock.startReadTimer != nil {
		sock.startReadTimer.Stop()
	}
	sock.startRead.Do(func() { close(sock.done) })
	<-sock.done
}

func (h *BridgeHandler) cleanupTCPSockets() {
	h.tcpQuotaMu.Lock()
	h.tcpClosed = true
	for _, cancel := range h.tcpDials {
		cancel()
	}
	h.tcpQuotaMu.Unlock()

	h.tcpListeners.Range(func(key, value any) bool {
		entry := value.(*managedTCPListener)
		h.tcpListeners.CompareAndDelete(key, entry)
		entry.closeMu.Do(func() {
			close(entry.closed)
			_ = entry.listener.Close()
		})
		<-entry.done
		return true
	})

	h.tcpSockets.Range(func(key, value any) bool {
		sock := value.(*managedTCPSocket)
		h.closeTCPSocket(sock)
		slog.Info("jsplugin: closed TCP socket on cleanup",
			"plugin", h.service.plugin.EntryPath,
			"socketId", key)
		return true
	})
}
