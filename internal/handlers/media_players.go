package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"songloft/internal/mediaplayer"
	"songloft/internal/services"
)

type MediaPlayersHandler struct {
	players *mediaplayer.Service
	auth    *services.AuthService
}

func NewMediaPlayersHandler(players *mediaplayer.Service, auth *services.AuthService) *MediaPlayersHandler {
	return &MediaPlayersHandler{players: players, auth: auth}
}

func playerRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	d.DisallowUnknownFields()
	err := d.Decode(target)
	if err == nil {
		if trailing := d.Decode(new(any)); trailing == io.EOF {
			return true
		} else {
			err = trailing
		}
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		playerError(w, mediaplayer.ErrTooLarge)
	} else {
		respondError(w, http.StatusBadRequest, "无效的媒体设备请求", nil)
	}
	return false
}

func playerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, mediaplayer.ErrTooLarge):
		respondError(w, http.StatusRequestEntityTooLarge, "媒体设备请求或队列过大", nil)
	case errors.Is(err, mediaplayer.ErrTimeout):
		respondError(w, http.StatusGatewayTimeout, "媒体设备响应超时，请先检查播放状态", nil)
	case errors.Is(err, mediaplayer.ErrInvalid):
		respondError(w, http.StatusBadRequest, "无效的媒体设备请求", nil)
	case errors.Is(err, mediaplayer.ErrNotFound):
		respondError(w, http.StatusNotFound, "媒体设备或播放资源不存在", nil)
	case errors.Is(err, mediaplayer.ErrInteraction):
		respondError(w, http.StatusConflict, "请先在播放器页面交互", nil)
	case errors.Is(err, mediaplayer.ErrConflict):
		respondError(w, http.StatusConflict, "媒体设备拒绝该操作", nil)
	case errors.Is(err, mediaplayer.ErrUnavailable):
		respondError(w, http.StatusServiceUnavailable, "媒体设备暂时不可用", nil)
	default:
		respondError(w, http.StatusInternalServerError, "媒体设备服务出错", nil)
	}
}

// @Summary 获取媒体设备快照
// @Description 列出已注册的媒体设备、播放状态和支持的控制动作。
// @Tags 系统管理
// @Produce json
// @Success 200 {object} mediaplayer.Snapshot "媒体设备快照"
// @Security BearerAuth
// @Router /media-players [get]
func (h *MediaPlayersHandler) List(w http.ResponseWriter, r *http.Request) {
	result, err := h.players.List(r.Context())
	if err != nil {
		playerError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, result)
}

// @Summary 查询单个媒体设备
// @Description 读取按稳定 ID 标识的播放器和最近状态。
// @Tags 系统管理
// @Produce json
// @Param id path string true "媒体设备 ID"
// @Success 200 {object} mediaplayer.Device "媒体设备状态"
// @Failure 404 {object} map[string]string "设备不存在"
// @Security BearerAuth
// @Router /media-players/{id} [get]
func (h *MediaPlayersHandler) Get(w http.ResponseWriter, r *http.Request) {
	result, err := h.players.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		playerError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, result)
}

// @Summary 指定媒体设备播放曲库内容
// @Description 替换播放任务，支持 song、radio、playlist 或最多 2000 个 ID 的 queue。start_index 从 0 开始，position 单位为秒。重试沿用 request_id，同设备 2 分钟内重复请求返回原结果。expected_session_id 为空字符串要求设备空闲。受理后通过快照确认播放。
// @Tags 系统管理
// @Accept json
// @Produce json
// @Param id path string true "媒体设备 ID"
// @Param request body mediaplayer.PlayRequest true "播放来源与请求标识"
// @Success 200 {object} mediaplayer.PlayResult "已受理的会话"
// @Failure 400 {object} map[string]string "无效播放来源或参数"
// @Failure 401 {object} map[string]string "凭证无效或已过期"
// @Failure 403 {object} map[string]string "凭证不允许控制设备"
// @Failure 404 {object} map[string]string "设备或资源不存在"
// @Failure 409 {object} map[string]string "会话变化、请求冲突或不支持播放来源"
// @Failure 413 {object} map[string]string "队列或请求过大"
// @Failure 503 {object} map[string]string "设备不可用"
// @Failure 504 {object} map[string]string "设备响应超时"
// @Security BearerAuth
// @Router /media-players/{id}/play [post]
func (h *MediaPlayersHandler) Play(w http.ResponseWriter, r *http.Request) {
	var input mediaplayer.PlayRequest
	if !playerRequest(w, r, &input) {
		return
	}
	result, err := h.players.Play(r.Context(), chi.URLParam(r, "id"), input)
	if err != nil {
		playerError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, result)
}

// @Summary 分页读取设备播放队列
// @Description 只读设备提供者的当前队列。offset 默认为 0，limit 默认为 100。翻页携带会话和版本可避免拼接不同队列。
// @Tags 系统管理
// @Produce json
// @Param id path string true "媒体设备 ID"
// @Param offset query int false "起始索引" minimum(0) default(0)
// @Param limit query int false "每页数量" minimum(1) maximum(100) default(100)
// @Param session_id query string false "预期会话"
// @Param queue_revision query int false "预期队列版本"
// @Success 200 {object} mediaplayer.Queue "当前队列页"
// @Failure 400 {object} map[string]string "无效分页参数"
// @Failure 401 {object} map[string]string "凭证无效或已过期"
// @Failure 403 {object} map[string]string "凭证不允许控制设备"
// @Failure 404 {object} map[string]string "设备不存在"
// @Failure 409 {object} map[string]string "队列已变化或设备不支持"
// @Failure 503 {object} map[string]string "设备不可用"
// @Failure 504 {object} map[string]string "设备响应超时"
// @Security BearerAuth
// @Router /media-players/{id}/queue [get]
func (h *MediaPlayersHandler) Queue(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	q := mediaplayer.QueueQuery{Limit: mediaplayer.MaxQueuePage, SessionID: values.Get("session_id")}
	var err error
	if values.Has("offset") {
		q.Offset, err = strconv.Atoi(values.Get("offset"))
	}
	if err == nil && values.Has("limit") {
		q.Limit, err = strconv.Atoi(values.Get("limit"))
	}
	if err == nil && values.Has("queue_revision") {
		q.QueueRevision, err = strconv.ParseInt(values.Get("queue_revision"), 10, 64)
		if q.QueueRevision < 1 {
			err = mediaplayer.ErrInvalid
		}
	}
	if err != nil {
		playerError(w, mediaplayer.ErrInvalid)
		return
	}
	page, err := h.players.Queue(r.Context(), chi.URLParam(r, "id"), q)
	if err != nil {
		playerError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, page)
}

// @Summary 控制媒体设备
// @Description 设备受理后返回 204。传 request_id 时按设备缓存回执 2 分钟，重传同一动作沿用原 ID，参数不一致返回 409。play 恢复现有播放，set_volume 使用 0 至 1 的值。seek 使用秒，set_play_mode 设置播放模式，play_at 需要 session_id、queue_revision 和从 0 开始的 index。通过设备状态确认实际结果。
// @Tags 系统管理
// @Accept json
// @Produce json
// @Param id path string true "媒体设备 ID"
// @Param request_id query string false "每次操作分配的唯一 ID，1 至 128 字节，旧客户端可省略"
// @Param request body mediaplayer.Action true "播放动作"
// @Success 204 "设备已受理"
// @Failure 400 {object} map[string]string "参数无效"
// @Failure 401 {object} map[string]string "凭证无效或已过期"
// @Failure 403 {object} map[string]string "凭证不允许控制设备"
// @Failure 404 {object} map[string]string "设备不存在"
// @Failure 409 {object} map[string]string "动作与设备能力或状态冲突"
// @Failure 413 {object} map[string]string "请求过大"
// @Failure 503 {object} map[string]string "设备暂时不可用"
// @Failure 504 {object} map[string]string "设备响应超时"
// @Security BearerAuth
// @Router /media-players/{id}/actions [post]
func (h *MediaPlayersHandler) Control(w http.ResponseWriter, r *http.Request) {
	var input mediaplayer.Action
	if !playerRequest(w, r, &input) {
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	ids, present := query["request_id"]
	if err != nil || (present && (len(ids) != 1 || ids[0] == "")) {
		playerError(w, mediaplayer.ErrInvalid)
		return
	}
	input.RequestID = query.Get("request_id")
	if err := h.players.Control(r.Context(), chi.URLParam(r, "id"), input); err != nil {
		playerError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// @Summary 订阅媒体设备状态
// @Description SSE 首帧及每次实质变化发送 snapshot 事件，data 为完整设备快照。断线后重连即可恢复。
// @Tags 系统管理
// @Produce text/event-stream
// @Success 200 {string} string "SSE 事件流"
// @Security BearerAuth
// @Router /media-players/events [get]
func (h *MediaPlayersHandler) Events(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, err := h.players.List(ctx); err != nil {
		playerError(w, err)
		return
	}
	unsubscribe := h.players.Subscribe()
	defer unsubscribe()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	write := func(frame string) bool {
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		defer func() { _ = controller.SetWriteDeadline(time.Time{}) }()
		if _, err := io.WriteString(w, frame); err != nil {
			return false
		}
		return controller.Flush() == nil
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		snapshot, changed := h.players.Observe()
		data, err := json.Marshal(snapshot)
		if err != nil || !write(fmt.Sprintf("event: snapshot\ndata: %s\n\n", data)) {
			return
		}
		waiting := true
		for waiting {
			select {
			case <-ctx.Done():
				return
			case <-h.players.Done():
				return
			case <-changed:
				waiting = false
			case <-heartbeat.C:
				if _, err := h.auth.ValidateToken(ctx, token); err != nil || !write(": heartbeat\n\n") {
					return
				}
			}
		}
	}
}

// @Summary 生成 Lynx 设备凭证
// @Description 仅登录会话可用。生成客户端可保存的设备密钥和当前进程的所有者密钥。
// @Tags 系统管理
// @Produce json
// @Success 200 {object} mediaplayer.ClientKeys "客户端凭证"
// @Security BearerAuth
// @Router /media-player-client/keys [post]
func (h *MediaPlayersHandler) ClientKeys(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, mediaplayer.NewClientKeys())
}

// @Summary 注册 Lynx 媒体播放器
// @Description 仅登录会话可用。为已启用远程控制的客户端建立或恢复设备租约。
// @Tags 系统管理
// @Accept json
// @Produce json
// @Param request body mediaplayer.Registration true "客户端注册"
// @Success 200 {object} mediaplayer.RegistrationResult "设备及其租约"
// @Failure 400 {object} map[string]string "参数无效"
// @Failure 409 {object} map[string]string "设备由另一个客户端会话持有"
// @Security BearerAuth
// @Router /media-player-client/registration [put]
func (h *MediaPlayersHandler) Register(w http.ResponseWriter, r *http.Request) {
	var input mediaplayer.Registration
	if !playerRequest(w, r, &input) {
		return
	}
	result, err := h.players.Register(r.Context(), input)
	if err != nil {
		playerError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, result)
}

// @Summary 注销 Lynx 媒体播放器
// @Description 仅登录会话可用。关闭客户端远程控制时移除设备。传入 lease 时仅释放匹配的租约。移除设备时传入本地开关的递增 revision。
// @Tags 系统管理
// @Accept json
// @Produce json
// @Param request body mediaplayer.Unregistration true "客户端注册密钥与租约或版本"
// @Success 204 "设备已注销"
// @Failure 400 {object} map[string]string "参数无效"
// @Security BearerAuth
// @Router /media-player-client/registration [delete]
func (h *MediaPlayersHandler) Unregister(w http.ResponseWriter, r *http.Request) {
	var input mediaplayer.Unregistration
	if !playerRequest(w, r, &input) {
		return
	}
	if err := h.players.Unregister(r.Context(), input); err != nil {
		playerError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// @Summary 同步 Lynx 播放状态和远程命令
// @Description 仅登录会话可用。续租、上报完整状态、确认上一条命令，并等待下一条命令，最多等待 15 秒。
// @Tags 系统管理
// @Accept json
// @Produce json
// @Param request body mediaplayer.Exchange true "状态、租约和可选命令确认"
// @Success 200 {object} mediaplayer.ExchangeResult "下一条命令或空响应"
// @Failure 400 {object} map[string]string "参数无效"
// @Failure 409 {object} map[string]string "租约失效或请求已过期"
// @Security BearerAuth
// @Router /media-player-client/exchange [post]
func (h *MediaPlayersHandler) Exchange(w http.ResponseWriter, r *http.Request) {
	var input mediaplayer.Exchange
	if !playerRequest(w, r, &input) {
		return
	}
	result, err := h.players.Exchange(r.Context(), input)
	if err != nil {
		if r.Context().Err() == nil {
			playerError(w, err)
		}
		return
	}
	respondJSON(w, http.StatusOK, result)
}

// @Summary 验证 Lynx 媒体命令
// @Description 仅登录会话可用。客户端执行已下发的动作前验证命令、期限和当前设备租约。
// @Tags 系统管理
// @Accept json
// @Produce json
// @Param request body mediaplayer.CommandClaim true "租约和命令 ID"
// @Success 200 {object} mediaplayer.CommandPermit "命令剩余有效期（毫秒）"
// @Failure 400 {object} map[string]string "参数无效"
// @Failure 409 {object} map[string]string "租约或命令已失效"
// @Security BearerAuth
// @Router /media-player-client/command-claim [post]
func (h *MediaPlayersHandler) ClaimCommand(w http.ResponseWriter, r *http.Request) {
	var input mediaplayer.CommandClaim
	if !playerRequest(w, r, &input) {
		return
	}
	permit, err := h.players.ClaimCommand(input)
	if err != nil {
		playerError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, permit)
}
