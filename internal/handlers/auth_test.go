package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"songloft/internal/database"
	"songloft/internal/database/testutil"
	"songloft/internal/middleware"
	"songloft/internal/models"
	"songloft/internal/services"
)

// newAuthHandlerForTest 启动 :memory: SQLite + 真实 AuthService,
// 返回构造好的 handler。AuthService 是 stateful 的(token 缓存),所以每个测试独占一份。
func newAuthHandlerForTest(t *testing.T) *AuthHandler {
	t.Helper()
	return newAuthHandlerOnDB(t, testutil.OpenMemoryDB(t))
}

func newAuthHandlerOnDB(t *testing.T, mdb database.DB) *AuthHandler {
	t.Helper()
	secret, err := services.GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := mdb.ConfigRepository().Set(context.Background(), &models.Config{
		Key:   "jwt_secret",
		Value: secret,
	}); err != nil {
		t.Fatalf("seed jwt_secret: %v", err)
	}

	svc, err := services.NewAuthService(mdb, "admin", "password")
	if err != nil {
		t.Fatalf("create auth service: %v", err)
	}
	t.Cleanup(svc.Close)
	return NewAuthHandler(svc)
}

// TestAuthHandler_Login 测试登录处理器
func TestAuthHandler_Login(t *testing.T) {
	handler := newAuthHandlerForTest(t)

	loginReq := models.LoginRequest{
		Username: "admin",
		Password: "password",
	}

	jsonData, _ := json.Marshal(loginReq)
	req := httptest.NewRequest("POST", "/auth/login", bytes.NewBuffer(jsonData))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	handler.Login(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("Expected status code %d, got %d", http.StatusOK, rr.Code)
	}

	var resp models.LoginResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("Failed to unmarshal response: %v", err)
	}

	if resp.AccessToken == "" {
		t.Error("AccessToken should not be empty")
	}
	if resp.RefreshToken == "" {
		t.Error("RefreshToken should not be empty")
	}
	if resp.ExpiresIn <= 0 {
		t.Error("ExpiresIn should be positive")
	}
	if resp.TokenType != "Bearer" {
		t.Errorf("Expected TokenType Bearer, got %s", resp.TokenType)
	}
}

// TestAuthHandler_Login_InvalidRequest 测试登录处理器 - 无效请求
func TestAuthHandler_Login_InvalidRequest(t *testing.T) {
	handler := newAuthHandlerForTest(t)

	req := httptest.NewRequest("POST", "/auth/login", bytes.NewBuffer([]byte("{invalid-json}")))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	handler.Login(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("Expected status code %d, got %d", http.StatusBadRequest, rr.Code)
	}
}

// TestAuthHandler_Login_ServiceError 测试登录处理器 - 服务错误（密码错误）
func TestAuthHandler_Login_ServiceError(t *testing.T) {
	handler := newAuthHandlerForTest(t)

	loginReq := models.LoginRequest{
		Username: "admin",
		Password: "wrong-password",
	}

	jsonData, _ := json.Marshal(loginReq)
	req := httptest.NewRequest("POST", "/auth/login", bytes.NewBuffer(jsonData))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	handler.Login(rr, req)

	if rr.Code != http.StatusUnauthorized {
		t.Errorf("Expected status code %d, got %d", http.StatusUnauthorized, rr.Code)
	}
}

// TestAuthHandler_RefreshToken 测试刷新token处理器
func TestAuthHandler_RefreshToken(t *testing.T) {
	handler := newAuthHandlerForTest(t)

	// 先登录获取真实的 refresh token
	loginReq := models.LoginRequest{
		Username: "admin",
		Password: "password",
	}
	loginData, _ := json.Marshal(loginReq)
	loginRequest := httptest.NewRequest("POST", "/auth/login", bytes.NewBuffer(loginData))
	loginRequest.Header.Set("Content-Type", "application/json")
	loginRecorder := httptest.NewRecorder()
	handler.Login(loginRecorder, loginRequest)

	var loginResp models.LoginResponse
	json.Unmarshal(loginRecorder.Body.Bytes(), &loginResp)

	refreshReq := models.RefreshTokenRequest{
		RefreshToken: loginResp.RefreshToken,
	}

	jsonData, _ := json.Marshal(refreshReq)
	req := httptest.NewRequest("POST", "/auth/refresh", bytes.NewBuffer(jsonData))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	handler.RefreshToken(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("Expected status code %d, got %d", http.StatusOK, rr.Code)
	}

	var resp services.RefreshResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("Failed to unmarshal response: %v", err)
	}

	if resp.AccessToken == "" {
		t.Error("AccessToken should not be empty")
	}
	if resp.RefreshToken == "" {
		t.Error("RefreshToken should not be empty")
	}
}

// TestAuthHandler_RefreshToken_InvalidRequest 测试刷新token处理器 - 无效请求
func TestAuthHandler_RefreshToken_InvalidRequest(t *testing.T) {
	handler := newAuthHandlerForTest(t)

	req := httptest.NewRequest("POST", "/auth/refresh", bytes.NewBuffer([]byte("{invalid-json}")))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	handler.RefreshToken(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("Expected status code %d, got %d", http.StatusBadRequest, rr.Code)
	}
}

// TestAuthHandler_Logout 测试登出处理器
func TestAuthHandler_Logout(t *testing.T) {
	handler := newAuthHandlerForTest(t)

	loginReq := models.LoginRequest{
		Username: "admin",
		Password: "password",
	}
	loginData, _ := json.Marshal(loginReq)
	loginRequest := httptest.NewRequest("POST", "/auth/login", bytes.NewBuffer(loginData))
	loginRequest.Header.Set("Content-Type", "application/json")
	loginRecorder := httptest.NewRecorder()
	handler.Login(loginRecorder, loginRequest)

	var loginResp models.LoginResponse
	json.Unmarshal(loginRecorder.Body.Bytes(), &loginResp)

	req := httptest.NewRequest("POST", "/auth/logout", nil)
	req.Header.Set("Authorization", "Bearer "+loginResp.AccessToken)
	req.Header.Set("X-Client-ID", "test-client")

	rr := httptest.NewRecorder()
	middleware.AuthMiddleware(handler.authService)(middleware.RequireLoginSession(http.HandlerFunc(handler.Logout))).ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("Expected status code %d, got %d", http.StatusOK, rr.Code)
	}
}

// TestAuthHandler_ListTokens 测试列出token处理器
func TestAuthHandler_ListTokens(t *testing.T) {
	handler := newAuthHandlerForTest(t)

	req := httptest.NewRequest("GET", "/auth/tokens", nil)
	req.Header.Set("Authorization", "Bearer test-access-token")

	rr := httptest.NewRecorder()
	handler.ListTokens(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("Expected status code %d, got %d", http.StatusOK, rr.Code)
	}

	var resp map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("Failed to unmarshal response: %v", err)
	}

	if resp["limit"] != float64(20) {
		t.Errorf("Expected limit 20, got %v", resp["limit"])
	}
}

func TestAuthHandlerLogoutRequiresHeader(t *testing.T) {
	handler := newAuthHandlerForTest(t)
	ctx := context.Background()
	login, err := handler.authService.Login(ctx, "admin", "password", "player")
	if err != nil {
		t.Fatal(err)
	}
	route := middleware.AuthMiddleware(handler.authService)(middleware.RequireLoginSession(http.HandlerFunc(handler.Logout)))

	request := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	query := request.URL.Query()
	query.Set("access_token", login.AccessToken)
	request.URL.RawQuery = query.Encode()
	response := httptest.NewRecorder()
	route.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("query-authenticated logout returned %d", response.Code)
	}

	request = httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	request.Header.Set("Authorization", "Bearer "+login.AccessToken)
	response = httptest.NewRecorder()
	route.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("header-authenticated logout returned %d", response.Code)
	}
	if _, err := handler.authService.ValidateToken(ctx, login.AccessToken); err == nil {
		t.Fatal("logout left access token active")
	}
	if _, err := handler.authService.RefreshToken(ctx, login.RefreshToken, "player"); err == nil {
		t.Fatal("logout left refresh token active")
	}
}

func TestAuthHandlerListTokensCountsFilteredEmptyPage(t *testing.T) {
	handler := newAuthHandlerForTest(t)
	ctx := context.Background()
	for range 2 {
		if _, err := handler.authService.Login(ctx, "admin", "password", "player"); err != nil {
			t.Fatal(err)
		}
	}
	request := httptest.NewRequest(http.MethodGet, "/auth/tokens?type=refresh&limit=1&offset=5", nil)
	response := httptest.NewRecorder()
	handler.ListTokens(response, request)
	var page struct {
		Tokens []models.AuthToken
		Total  int
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || len(page.Tokens) != 0 || page.Total != 2 {
		t.Fatalf("status=%d page=%+v", response.Code, page)
	}
}

func TestAuthHandlerRefreshDistinguishesStorageFailure(t *testing.T) {
	db := testutil.OpenMemoryDB(t)
	handler := newAuthHandlerOnDB(t, db)
	ctx := context.Background()
	login, err := handler.authService.Login(ctx, "admin", "password", "player")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB().ExecContext(ctx, `CREATE TRIGGER fail_refresh BEFORE INSERT ON auth_tokens
		WHEN NEW.token_type = 'refresh' BEGIN SELECT RAISE(ABORT, 'test write failure'); END`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		token  string
		status int
	}{
		{"invalid token", http.StatusUnauthorized},
		{login.RefreshToken, http.StatusInternalServerError},
	} {
		body, err := json.Marshal(models.RefreshTokenRequest{RefreshToken: tc.token})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/auth/refresh", bytes.NewReader(body))
		response := httptest.NewRecorder()
		handler.RefreshToken(response, request)
		if response.Code != tc.status {
			t.Fatalf("status %d, want %d", response.Code, tc.status)
		}
	}
}
