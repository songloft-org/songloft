package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// handlerReturning 返回一个固定响应状态码的处理器。
func handlerReturning(status int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
	})
}

func doLogin(h http.Handler, remoteAddr string) int {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req.RemoteAddr = remoteAddr
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestLoginRateLimiter_LocksAfterThreshold(t *testing.T) {
	l := NewLoginRateLimiter()
	h := l.Middleware(handlerReturning(http.StatusUnauthorized))
	const ip = "203.0.113.7:12345"

	// 前 failThreshold 次应穿透到下游（返回 401），不被限流
	for i := 0; i < failThreshold; i++ {
		if code := doLogin(h, ip); code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次应为 401，实际 %d", i+1, code)
		}
	}

	// 越过阈值后应被封禁，返回 429 且带 Retry-After
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
	req.RemoteAddr = ip
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("阈值后应为 429，实际 %d", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("429 响应应带 Retry-After 头")
	}
}

func TestLoginRateLimiter_LoopbackExempt(t *testing.T) {
	l := NewLoginRateLimiter()
	h := l.Middleware(handlerReturning(http.StatusUnauthorized))

	// 回环地址无论失败多少次都不应被限流
	for i := 0; i < failThreshold*3; i++ {
		if code := doLogin(h, "127.0.0.1:5555"); code != http.StatusUnauthorized {
			t.Fatalf("回环第 %d 次应始终为 401，实际 %d", i+1, code)
		}
	}
}

func TestLoginRateLimiter_SuccessResets(t *testing.T) {
	l := NewLoginRateLimiter()
	const ip = "203.0.113.8:4444"

	failH := l.Middleware(handlerReturning(http.StatusUnauthorized))
	okH := l.Middleware(handlerReturning(http.StatusOK))

	// 失败若干次（未到阈值），然后成功一次应清零计数
	for i := 0; i < failThreshold-1; i++ {
		doLogin(failH, ip)
	}
	if code := doLogin(okH, ip); code != http.StatusOK {
		t.Fatalf("成功登录应为 200，实际 %d", code)
	}

	// 清零后应能重新从头累计 failThreshold 次而不被提前封禁
	for i := 0; i < failThreshold; i++ {
		if code := doLogin(failH, ip); code != http.StatusUnauthorized {
			t.Fatalf("清零后第 %d 次应为 401，实际 %d", i+1, code)
		}
	}
}

// TestLoginRateLimiter_TrustedProxyUsesForwardedIP 配置可信代理后，限流按 XFF 里的
// 真实客户端 IP 记账；不同客户端互不影响。
func TestLoginRateLimiter_TrustedProxyUsesForwardedIP(t *testing.T) {
	l := NewLoginRateLimiterWithTrustedProxies([]string{"127.0.0.1"})
	h := l.Middleware(handlerReturning(http.StatusUnauthorized))
	do := func(xff string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("X-Forwarded-For", xff)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	for i := 0; i < failThreshold; i++ {
		if code := do("203.0.113.7, 127.0.0.1"); code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次应为 401，实际 %d", i+1, code)
		}
	}
	if code := do("203.0.113.7, 127.0.0.1"); code != http.StatusTooManyRequests {
		t.Fatalf("同一真实 IP 越过阈值应为 429，实际 %d", code)
	}
	if code := do("203.0.113.9"); code != http.StatusUnauthorized {
		t.Fatalf("另一真实 IP 不应被连带封禁，实际 %d", code)
	}
}

// TestLoginRateLimiter_UntrustedHeaderIgnored 未配置可信代理时忽略 XFF，
// 客户端不能靠伪造头绕过限流。
func TestLoginRateLimiter_UntrustedHeaderIgnored(t *testing.T) {
	h := NewLoginRateLimiter().Middleware(handlerReturning(http.StatusUnauthorized))
	for i := 0; i < failThreshold*2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
		req.RemoteAddr = "127.0.0.1:5555"
		req.Header.Set("X-Forwarded-For", "203.0.113.7")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("回环 + 伪造 XFF 第 %d 次应始终放行，实际 %d", i+1, rec.Code)
		}
	}
}
