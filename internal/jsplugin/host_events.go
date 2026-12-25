package jsplugin

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"songloft/internal/jsruntime"
)

const (
	// hostEventRetryMin / hostEventRetryMax 事件队列满时的重试退避区间。
	hostEventRetryMin = 2 * time.Millisecond
	hostEventRetryMax = 50 * time.Millisecond
	// hostEventStallTimeout 单个事件因队列满而阻塞的最长时间。
	//
	// 超过后调用方应放弃并关闭对应资源：阻塞本身是为了对上游施加背压，
	// 但插件永久不消费时不能让 goroutine 与配额无限期挂住。
	hostEventStallTimeout = 30 * time.Second
)

// deliverWithBackoff 投递宿主事件，队列满时阻塞重试。
//
// 这是数据流场景的背压手段：投递失败意味着 JS 侧消费慢于宿主生产，此时**不能丢数据**
// （音频流丢一段就是不可恢复的爆音），而应停止读取上游 socket，让 TCP 接收窗口
// 自然反压到对端。ctx 取消、abort 关闭或遇到不可恢复错误时返回 false。
func (h *BridgeHandler) deliverWithBackoff(ctx context.Context, abort <-chan struct{}, eventType, id, data string) bool {
	delay := hostEventRetryMin
	for {
		err := h.deliverHostEvent(eventType, id, data)
		if err == nil {
			return true
		}
		if !errors.Is(err, jsruntime.ErrHostEventQueueFull) {
			slog.Debug("jsplugin: host event delivery failed",
				"type", eventType, "id", id, "error", err)
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-abort:
			return false
		case <-time.After(delay):
		}
		if delay < hostEventRetryMax {
			delay *= 2
			if delay > hostEventRetryMax {
				delay = hostEventRetryMax
			}
		}
	}
}

// deliverWithStallBudget 在 hostEventStallTimeout（或 handler 上注入的覆盖值）预算内阻塞投递事件。
func (h *BridgeHandler) deliverWithStallBudget(ctx context.Context, abort <-chan struct{}, eventType, id, data string) bool {
	budget := hostEventStallTimeout
	if h.eventStallTimeout > 0 {
		budget = h.eventStallTimeout
	}
	stallCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	return h.deliverWithBackoff(stallCtx, abort, eventType, id, data)
}
