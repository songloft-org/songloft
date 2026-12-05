package app

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"songloft/internal/handlers"
)

//go:embed fnos_setup.html
var fnosSetupPage []byte

var fnosClient = &http.Client{
	Timeout: 3 * time.Second,
	Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/trim_open_gateway_apiscope.socket")
		},
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type fnosLibraryResponse struct {
	Paths []string `json:"paths"`
}

func fnosSharedPaths(ctx context.Context) ([]string, error) {
	paths := strings.Split(os.Getenv("TRIM_DATA_ACCESSIBLE_PATHS"), ":")
	if token := os.Getenv("TRIM_API_TOKEN"); token != "" {
		body, err := json.Marshal(map[string]any{
			"reqId":   "songloft-library",
			"req":     "trim.file.getSharedAccessibleFolders",
			"appName": os.Getenv("TRIM_APPNAME"),
			"data":    struct{}{},
		})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/api/v1/trimapp", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := fnosClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		var result struct {
			Code *int                `json:"code"`
			Data fnosLibraryResponse `json:"data"`
		}
		if res.StatusCode != http.StatusOK ||
			json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&result) != nil || result.Code == nil || *result.Code != 0 {
			return nil, errors.New("fnOS did not return the shared directory grants")
		}
		paths = result.Data.Paths
	}

	cleaned := make([]string, 0, len(paths))
	for _, path := range paths {
		if filepath.IsAbs(path) && filepath.Clean(path) != string(filepath.Separator) {
			cleaned = append(cleaned, filepath.Clean(path))
		}
	}
	slices.Sort(cleaned)
	return slices.Compact(cleaned), nil
}

func validateFNOSMusicPath(ctx context.Context, path string) error {
	paths, err := fnosSharedPaths(ctx)
	if err != nil {
		return errors.New("无法读取飞牛的目录授权，请重试")
	}
	if !slices.Contains(paths, path) {
		return errors.New("请先在飞牛应用设置中授权此目录")
	}
	dir, err := os.Open(path)
	if err != nil {
		return errors.New("无法打开已授权目录，请检查存储卷和读取权限")
	}
	defer dir.Close()
	if _, err := dir.Readdirnames(1); err != nil && err != io.EOF {
		return errors.New("无法列出已授权目录的内容")
	}
	return nil
}

// getFNOSLibrary
// @Summary 获取飞牛已授权的音乐目录
// @Description 仅飞牛原生包启用。返回管理员通过飞牛授权给应用的目录，要求正常登录会话。
// @Tags 扫描管理
// @Produce json
// @Success 200 {object} fnosLibraryResponse "已授权目录"
// @Failure 503 {object} map[string]string "飞牛授权服务暂不可用"
// @Security BearerAuth
// @Router /settings/fnos-library [get]
func (a *App) getFNOSLibrary(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	paths, err := fnosSharedPaths(r.Context())
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "无法读取飞牛的目录授权，请稍后重试", "detail": ""})
		return
	}
	_ = json.NewEncoder(w).Encode(fnosLibraryResponse{Paths: paths})
}

// openFNOS
// @Summary 打开飞牛原生应用
// @Description 仅飞牛原生包启用。路径在服务根目录，音乐目录可读时转到内嵌播放器，否则转到曲库设置。
// @Tags 系统管理
// @Produce html
// @Success 302 {string} string "播放器或曲库设置地址"
// @Router /fnos/ [get]
func (a *App) openFNOS(w http.ResponseWriter, r *http.Request) {
	var setting handlers.MusicPathSetting
	location := a.config.BasePath + "/fnos/setup"
	if a.configService.GetJSON("music_path", &setting) == nil && validateFNOSMusicPath(r.Context(), setting.Path) == nil {
		location = a.config.BasePath + "/"
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, location, http.StatusFound)
}

// serveFNOSSetup
// @Summary 打开飞牛曲库设置页面
// @Description 仅飞牛原生包启用。路径在服务根目录。目录和设置请求仍需登录。
// @Tags 系统管理
// @Produce html
// @Success 200 {string} string "曲库设置页面"
// @Router /fnos/setup [get]
func (a *App) serveFNOSSetup(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(fnosSetupPage)
}
