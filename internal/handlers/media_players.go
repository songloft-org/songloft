package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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
	if err := d.Decode(target); err != nil || d.Decode(new(any)) != io.EOF {
		respondError(w, http.StatusBadRequest, "无效的媒体设备请求", nil)
		return false
	}
	return true
}

func playerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, mediaplayer.ErrInvalid):
		respondError(w, http.StatusBadRequest, "无效的媒体设备请求", nil)
	case errors.Is(err, mediaplayer.ErrNotFound):
		respondError(w, http.StatusNotFound, "媒体设备不存在", nil)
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

// @Summary 控制媒体设备
// @Description 设备受理后返回 204。play 恢复现有播放，set_volume 使用 0 至 1 的值。通过设备状态确认实际结果。
// @Tags 系统管理
// @Accept json
// @Produce json
// @Param id path string true "媒体设备 ID"
// @Param request body mediaplayer.Action true "播放动作"
// @Success 204 "设备已受理"
// @Failure 400 {object} map[string]string "参数无效"
// @Failure 404 {object} map[string]string "设备不存在"
// @Failure 409 {object} map[string]string "动作与设备能力或状态冲突"
// @Failure 503 {object} map[string]string "设备暂时不可用"
// @Security BearerAuth
// @Router /media-players/{id}/actions [post]
func (h *MediaPlayersHandler) Control(w http.ResponseWriter, r *http.Request) {
	var input mediaplayer.Action
	if !playerRequest(w, r, &input) {
		return
	}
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
