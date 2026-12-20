package handlers

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sync"
	"time"

	"songloft/internal/httputil"
)

const (
	registryInstallJobTimeout = 3 * time.Minute
	registryInstallJobTTL     = 15 * time.Minute
	registryInstallMaxRunning = 2
	registryInstallMaxJobs    = 128
)

var installRequestIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{16,80}$`)

type registryInstallJobRequest struct {
	registryInstallRequest
	RequestID string `json:"request_id,omitempty"`
}

type registryInstallJobAccepted struct {
	JobID string `json:"job_id"`
}

type registryInstallResult struct {
	State           string                  `json:"state"`
	Status          int                     `json:"status,omitempty"`
	Message         string                  `json:"message,omitempty"`
	Body            *jsPluginUploadResponse `json:"body,omitempty"`
	ActivationError string                  `json:"activation_error,omitempty"`
	err             error
}

type registryInstallJob struct {
	fingerprint [sha256.Size]byte
	result      registryInstallResult
	finishedAt  time.Time
}

type registryInstallJobs struct {
	mu      sync.Mutex
	jobs    map[string]*registryInstallJob
	running int
	ctx     context.Context
	cancel  context.CancelFunc
	workers sync.WaitGroup
	install chan struct{}
}

func newRegistryInstallJobs() *registryInstallJobs {
	ctx, cancel := context.WithCancel(context.Background())
	return &registryInstallJobs{
		ctx: ctx, cancel: cancel, jobs: make(map[string]*registryInstallJob), install: make(chan struct{}, 1),
	}
}

// CloseInstallJobs stops accepting jobs and waits for active jobs to release
// the plugin manager and database before the app closes them.
func (h *JSPluginHandler) CloseInstallJobs() {
	jobs := h.installJobs
	jobs.mu.Lock()
	jobs.cancel()
	jobs.mu.Unlock()
	jobs.workers.Wait()
}

func (jobs *registryInstallJobs) prune(now time.Time) {
	for id, job := range jobs.jobs {
		if !job.finishedAt.IsZero() && now.Sub(job.finishedAt) >= registryInstallJobTTL {
			delete(jobs.jobs, id)
		}
	}
}

// handleRegistryInstallAsync 提交异步安装任务。
// @Summary 提交插件安装任务
// @Description 提交商店插件安装任务并立即返回 job_id。下载和安装独立于客户端连接，任务在后端进程内使用三分钟执行预算。可提供 16 至 80 字符的 request_id，以相同参数重试时复用原任务。任务终态保留 15 分钟，后端重启后进度丢失。下载权限、代理和覆盖规则与同步接口一致。
// @Tags JS插件管理
// @Accept json
// @Produce json
// @Param request body registryInstallJobRequest true "安装请求和可选的幂等请求 ID"
// @Success 202 {object} registryInstallJobAccepted "已受理或复用任务"
// @Failure 400 {object} models.ErrorResponse "无效请求参数"
// @Failure 409 {object} models.ErrorResponse "request_id 已用于其他参数"
// @Failure 429 {object} models.ErrorResponse "后台安装任务已达上限"
// @Failure 503 {object} models.ErrorResponse "服务正在关闭"
// @Security BearerAuth
// @Router /jsplugins/registry/install-async [post]
func (h *JSPluginHandler) handleRegistryInstallAsync(w http.ResponseWriter, r *http.Request) {
	var req registryInstallJobRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	if err := decoder.Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "请求格式错误", err)
		return
	}
	downloadURL, err := url.Parse(req.DownloadURL)
	if err != nil || downloadURL.Hostname() == "" || (downloadURL.Scheme != "http" && downloadURL.Scheme != "https") {
		respondError(w, http.StatusBadRequest, "download_url 必须是有效的 HTTP 或 HTTPS 地址", nil)
		return
	}
	id := req.RequestID
	if id == "" {
		id = rand.Text()
	} else if !installRequestIDPattern.MatchString(id) {
		respondError(w, http.StatusBadRequest, "request_id 格式错误", nil)
		return
	}

	// Keep a digest for deduplication without retaining private source tokens.
	payload, _ := json.Marshal(req.registryInstallRequest)
	fingerprint := sha256.Sum256(payload)
	jobs := h.installJobs
	jobs.mu.Lock()
	if jobs.ctx.Err() != nil {
		jobs.mu.Unlock()
		respondError(w, http.StatusServiceUnavailable, "服务正在关闭", nil)
		return
	}
	jobs.prune(time.Now())
	if job, ok := jobs.jobs[id]; ok {
		jobs.mu.Unlock()
		if job.fingerprint != fingerprint {
			respondError(w, http.StatusConflict, "request_id 已用于其他安装参数", nil)
			return
		}
	} else {
		if jobs.running >= registryInstallMaxRunning || len(jobs.jobs) >= registryInstallMaxJobs {
			jobs.mu.Unlock()
			w.Header().Set("Retry-After", "5")
			respondError(w, http.StatusTooManyRequests, "后台安装任务已达上限，请稍后重试", nil)
			return
		}
		job := &registryInstallJob{fingerprint: fingerprint, result: registryInstallResult{State: "queued"}}
		jobs.jobs[id] = job
		jobs.running++
		jobs.workers.Add(1)
		jobs.mu.Unlock()
		go h.runRegistryInstallJob(id, job, req.registryInstallRequest, path.Base(downloadURL.Path))
	}
	respondJSON(w, http.StatusAccepted, registryInstallJobAccepted{JobID: id})
}

func (h *JSPluginHandler) runRegistryInstallJob(id string, job *registryInstallJob, req registryInstallRequest, filename string) {
	jobs := h.installJobs
	defer jobs.workers.Done()
	ctx, cancel := context.WithTimeout(jobs.ctx, registryInstallJobTimeout)
	defer cancel()

	var result registryInstallResult
	defer func() {
		if recover() != nil {
			slog.Error("registry install job panicked", "job_id", id)
			result = registryInstallResult{State: "failed", Status: http.StatusInternalServerError, Message: "后台安装异常"}
		}
		jobs.mu.Lock()
		defer jobs.mu.Unlock()
		job.result = result
		job.finishedAt = time.Now()
		jobs.running--
	}()

	result = h.runRegistryInstall(ctx, ctx, httputil.NewDownloadClient(), req, func(state string) {
		jobs.mu.Lock()
		defer jobs.mu.Unlock()
		job.result.State = state
	})
	if result.State == "failed" && (errors.Is(result.err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		result.Status = http.StatusGatewayTimeout
		result.Message = "后台安装超时"
	}
	result.err = nil
	if result.Body != nil {
		result.Body.Message = result.Message
		for i := range result.Body.Results {
			result.Body.Results[i].FileName = filename
		}
	}
}

// handleRegistryInstallProgress 查询异步安装任务。
// @Summary 查询插件安装任务进度
// @Description 返回 queued、downloading、installing、activating、done、failed 或 conflict。查询成功返回 HTTP 200，终态 status 表示安装结果对应的 HTTP 状态。conflict 需要用户确认后用新的 request_id 和 overwrite=true 重新提交。启用或重载失败通过 activation_error 返回，已保存的插件可通过列表查看。
// @Tags JS插件管理
// @Produce json
// @Param job_id query string true "安装任务 ID"
// @Success 200 {object} registryInstallResult "进度或终态"
// @Failure 400 {object} models.ErrorResponse "缺少 job_id"
// @Failure 404 {object} models.ErrorResponse "任务不存在或已过期"
// @Security BearerAuth
// @Router /jsplugins/registry/install/progress [get]
func (h *JSPluginHandler) handleRegistryInstallProgress(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.URL.Query().Get("job_id")
	if id == "" {
		respondError(w, http.StatusBadRequest, "job_id 不能为空", nil)
		return
	}
	jobs := h.installJobs
	jobs.mu.Lock()
	jobs.prune(time.Now())
	job, ok := jobs.jobs[id]
	if !ok {
		jobs.mu.Unlock()
		respondError(w, http.StatusNotFound, "安装任务不存在或已过期", nil)
		return
	}
	result := job.result
	jobs.mu.Unlock()
	respondJSON(w, http.StatusOK, result)
}
