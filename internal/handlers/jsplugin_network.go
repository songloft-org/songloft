package handlers

import (
	"encoding/json"
	"net/http"

	"songloft/internal/middleware"
	"songloft/internal/services"
)

type pluginNetworkRestrictionSetting struct {
	Enabled bool `json:"enabled"`
}

type pluginNetworkRestrictionRequest struct {
	Enabled *bool `json:"enabled" binding:"required"`
}

// GetPluginNetworkRestrictionSetting 获取插件出站限制。
// @Summary 获取插件出站限制
// @Description 获取后端插件 TCP、fetch 和 httpStream 共用的出站限制开关，默认关闭。
// @Tags JS插件管理
// @Produce json
// @Success 200 {object} pluginNetworkRestrictionSetting "当前开关"
// @Security BearerAuth
// @Router /settings/plugin-network-restriction [get]
func (h *JSPluginHandler) GetPluginNetworkRestrictionSetting(w http.ResponseWriter, r *http.Request) {
	respondJSON(w, http.StatusOK, pluginNetworkRestrictionSetting{Enabled: h.configService.IsPluginNetworkRestricted()})
}

// UpdatePluginNetworkRestrictionSetting 更新插件出站限制。
// @Summary 更新插件出站限制
// @Description 启用后，插件 TCP、fetch 和 httpStream 只有在命中私网代理白名单时才可访问私网等非公网地址。新连接和新请求即时生效，已有连接和请求可以继续。启用时拒绝无法确认目标地址的代理请求。
// @Tags JS插件管理
// @Accept json
// @Produce json
// @Param request body pluginNetworkRestrictionRequest true "启用或关闭限制"
// @Success 200 {object} pluginNetworkRestrictionSetting "保存后的开关"
// @Failure 400 {object} map[string]string "请求格式错误或缺少 enabled"
// @Failure 403 {object} map[string]string "插件凭证无权修改设置"
// @Failure 500 {object} map[string]string "保存配置失败"
// @Security BearerAuth
// @Router /settings/plugin-network-restriction [put]
func (h *JSPluginHandler) UpdatePluginNetworkRestrictionSetting(w http.ResponseWriter, r *http.Request) {
	if rejectPluginNetworkSettingWrite(w, r) {
		return
	}
	var req pluginNetworkRestrictionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Enabled == nil {
		respondError(w, http.StatusBadRequest, "请求必须包含 enabled 布尔字段", err)
		return
	}
	if err := h.configService.SetJSON(services.PluginNetworkRestrictionKey, *req.Enabled); err != nil {
		respondError(w, http.StatusInternalServerError, "保存插件出站设置失败", err)
		return
	}
	h.manager.RefreshNetworkRestriction()
	respondJSON(w, http.StatusOK, pluginNetworkRestrictionSetting{Enabled: *req.Enabled})
}

func rejectPluginNetworkSettingWrite(w http.ResponseWriter, r *http.Request) bool {
	if !middleware.IsPluginCredential(r.Context()) {
		return false
	}
	respondError(w, http.StatusForbidden, "插件凭证无权修改插件出站设置", nil)
	return true
}
