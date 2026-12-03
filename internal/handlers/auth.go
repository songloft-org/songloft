package handlers

import (
	"encoding/json"
	"net/http"
	"strings"

	"songloft/internal/contextkeys"
	"songloft/internal/database"
	"songloft/internal/middleware"
	"songloft/internal/models"
	"songloft/internal/services"

	"github.com/go-chi/chi/v5"
)

// AuthHandler 认证处理器
type AuthHandler struct {
	authService *services.AuthService
}

// NewAuthHandler 创建认证处理器
func NewAuthHandler(authService *services.AuthService) *AuthHandler {
	return &AuthHandler{
		authService: authService,
	}
}

// Login 用户登录
// @Summary 用户登录
// @Description 用户登录获取访问令牌
// @Tags 认证管理
// @Accept json
// @Produce json
// @Param request body models.LoginRequest true "登录请求"
// @Success 200 {object} models.LoginResponse "登录成功"
// @Failure 400 {object} models.ErrorResponse "请求数据错误"
// @Failure 401 {object} models.ErrorResponse "用户名或密码错误"
// @Failure 500 {object} models.ErrorResponse "服务器错误"
// @Router /auth/login [post]
func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var req models.LoginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "无效的请求数据", err)
		return
	}

	// 获取客户端信息
	clientInfo := r.UserAgent()
	if clientInfo == "" {
		clientInfo = r.RemoteAddr
	}

	// 执行登录
	resp, err := h.authService.Login(ctx, req.Username, req.Password, clientInfo)
	if err != nil {
		respondError(w, http.StatusUnauthorized, "用户名或密码错误", err)
		return
	}

	respondJSON(w, http.StatusOK, resp)
}

// Logout 用户登出
// @Summary 用户登出
// @Description 用户登出，撤销当前访问令牌。仅正常登录的 Access Token 可调用，插件、永久令牌和 Refresh Token 返回 403。
// @Tags 认证管理
// @Accept json
// @Produce json
// @Success 200 {object} models.SuccessResponse "登出成功"
// @Failure 401 {object} models.ErrorResponse "未授权"
// @Failure 500 {object} models.ErrorResponse "服务器错误"
// @Security BearerAuth
// @Router /auth/logout [post]
// @Failure 403 {object} models.ErrorResponse "需要正常登录会话"
func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// 从请求上下文中获取当前客户端 ID（由 AuthMiddleware 设置）
	clientID := middleware.ClientIDFromContext(r.Context())

	// 使用中间件已校验的令牌原文。认证同时支持 Authorization 头和
	// ?access_token= 查询参数，只取 Header 会让 query 场景"登出成功"但令牌仍然有效。
	accessToken, ok := r.Context().Value(contextkeys.AccessTokenKey).(string)
	if !ok || accessToken == "" {
		// 兼容直接调用 handler 的场景（中间件未参与）。
		accessToken = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	if accessToken == "" {
		respondError(w, http.StatusUnauthorized, "缺少访问令牌", nil)
		return
	}

	// 执行登出
	if err := h.authService.Logout(ctx, accessToken, clientID); err != nil {
		respondError(w, http.StatusInternalServerError, "登出失败", err)
		return
	}

	respondJSON(w, http.StatusOK, models.SuccessResponse{
		Message: "登出成功",
	})
}

// RefreshToken 刷新令牌
// @Summary 刷新令牌
// @Description 使用刷新令牌获取新的访问令牌
// @Tags 认证管理
// @Accept json
// @Produce json
// @Param request body models.RefreshTokenRequest true "刷新令牌请求"
// @Success 200 {object} services.RefreshResponse "刷新成功"
// @Failure 400 {object} models.ErrorResponse "请求数据错误"
// @Failure 401 {object} models.ErrorResponse "刷新令牌无效"
// @Failure 500 {object} models.ErrorResponse "服务器错误"
// @Router /auth/refresh [post]
func (h *AuthHandler) RefreshToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var req models.RefreshTokenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "无效的请求数据", err)
		return
	}

	// 获取客户端信息
	clientInfo := r.UserAgent()
	if clientInfo == "" {
		clientInfo = r.RemoteAddr
	}

	// 执行刷新令牌
	resp, err := h.authService.RefreshToken(ctx, req.RefreshToken, clientInfo)
	if err != nil {
		respondError(w, http.StatusUnauthorized, "刷新令牌无效", err)
		return
	}

	respondJSON(w, http.StatusOK, resp)
}

// ListTokens 列出活跃令牌
// @Summary 列出活跃令牌
// @Description 获取当前用户的所有活跃令牌列表，仅正常登录的 Access Token 可调用；插件、永久令牌和 Refresh Token 返回 403。
// @Tags 认证管理
// @Accept json
// @Produce json
// @Param type query string false "令牌类型" Enums(access, refresh)
// @Param limit query int false "每页数量" default(20)
// @Param offset query int false "偏移量" default(0)
// @Success 200 {object} map[string]interface{} "令牌列表"
// @Failure 401 {object} models.ErrorResponse "未授权"
// @Failure 500 {object} models.ErrorResponse "服务器错误"
// @Security BearerAuth
// @Router /auth/tokens [get]
// @Failure 403 {object} models.ErrorResponse "需要正常登录会话"
func (h *AuthHandler) ListTokens(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	// 解析查询参数
	tokenType := r.URL.Query().Get("type")
	limit, offset := parsePagination(r, models.DefaultPaginationLimit, models.MaxPaginationLimit)

	// 构建过滤条件
	filter := &database.TokenFilter{
		TokenType: tokenType,
		Limit:     limit,
		Offset:    offset,
		OrderBy:   "created_at",
		Order:     "DESC",
	}

	// 获取令牌列表
	tokens, err := h.authService.ListActiveTokens(ctx, filter)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "获取令牌列表失败", err)
		return
	}

	// total 必须是库里的总数，不能是当前页条数，否则客户端无法翻页。
	total, err := h.authService.CountActiveTokens(ctx, filter)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "统计令牌数量失败", err)
		return
	}

	respondJSON(w, http.StatusOK, map[string]interface{}{
		"tokens": tokens,
		"total":  total,
		"limit":  limit,
		"offset": offset,
	})
}

// RevokeToken 撤销令牌
// @Summary 撤销令牌
// @Description 撤销指定的令牌，仅正常登录的 Access Token 可调用；插件、永久令牌和 Refresh Token 返回 403。
// @Tags 认证管理
// @Accept json
// @Produce json
// @Param token_id path string true "令牌ID"
// @Param request body models.RevokeTokenRequest true "撤销令牌请求"
// @Success 200 {object} models.SuccessResponse "撤销成功"
// @Failure 400 {object} models.ErrorResponse "请求数据错误"
// @Failure 401 {object} models.ErrorResponse "未授权"
// @Failure 500 {object} models.ErrorResponse "服务器错误"
// @Security BearerAuth
// @Router /auth/tokens/{token_id} [delete]
// @Failure 403 {object} models.ErrorResponse "需要正常登录会话"
func (h *AuthHandler) RevokeToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tokenID := chi.URLParam(r, "token_id")

	var req models.RevokeTokenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "无效的请求数据", err)
		return
	}

	// 获取客户端信息作为撤销者
	revokedBy := middleware.ClientIDFromContext(r.Context())
	if revokedBy == "" {
		revokedBy = "unknown"
	}

	// 执行撤销令牌
	if err := h.authService.RevokeToken(ctx, tokenID, revokedBy, req.Reason); err != nil {
		respondError(w, http.StatusInternalServerError, "撤销令牌失败", err)
		return
	}

	respondJSON(w, http.StatusOK, models.SuccessResponse{
		Message: "令牌已撤销",
	})
}
