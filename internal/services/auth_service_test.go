package services

import (
	"context"
	"testing"

	"songloft/internal/database"
	"songloft/internal/database/testutil"
	"songloft/internal/models"
)

// authTestEnv 把 :memory: SQLite 下 auth 测试需要的两个仓储打包好。
type authTestEnv struct {
	configs *database.ConfigRepository
	tokens  *database.TokenRepository
}

func newAuthTestEnv(t *testing.T) *authTestEnv {
	t.Helper()
	mdb := testutil.OpenMemoryDB(t)
	return &authTestEnv{
		configs: mdb.ConfigRepository(),
		tokens:  mdb.TokenRepository(),
	}
}

func (e *authTestEnv) seedJWTSecret(t *testing.T, secret string) {
	t.Helper()
	if err := e.configs.Set(context.Background(), &models.Config{Key: "jwt_secret", Value: secret}); err != nil {
		t.Fatalf("seed jwt_secret: %v", err)
	}
}

// TestNewAuthService 测试创建认证服务
func TestNewAuthService(t *testing.T) {
	env := newAuthTestEnv(t)
	env.seedJWTSecret(t, "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")

	service, err := NewAuthService(env.configs, env.tokens, "admin", "password")
	if err != nil {
		t.Fatalf("Failed to create auth service: %v", err)
	}

	if service == nil {
		t.Fatal("Auth service should not be nil")
	}
}

// TestGenerateSecret 测试生成密钥
func TestGenerateSecret(t *testing.T) {
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatalf("Failed to generate secret: %v", err)
	}

	if secret == "" {
		t.Error("Generated secret should not be empty")
	}

	if len(secret) != 64 {
		t.Errorf("Generated secret should be 64 characters long, got %d", len(secret))
	}
}

// TestAuthService_Login 测试登录功能
func TestAuthService_Login(t *testing.T) {
	env := newAuthTestEnv(t)
	secret, _ := GenerateSecret()
	env.seedJWTSecret(t, secret)

	service, err := NewAuthService(env.configs, env.tokens, "admin", "password")
	if err != nil {
		t.Fatalf("Failed to create auth service: %v", err)
	}

	resp, err := service.Login(context.Background(), "admin", "password", "test-client")
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}

	if resp.AccessToken == "" {
		t.Error("Access token should not be empty")
	}
	if resp.RefreshToken == "" {
		t.Error("Refresh token should not be empty")
	}
	if resp.ExpiresIn <= 0 {
		t.Error("ExpiresIn should be positive")
	}
	if resp.TokenType != "Bearer" {
		t.Errorf("TokenType should be 'Bearer', got '%s'", resp.TokenType)
	}

	if _, err := service.Login(context.Background(), "admin", "wrong-password", "test-client"); err == nil {
		t.Error("Login should fail with wrong password")
	}
}

// TestAuthService_Logout 测试登出功能
func TestAuthService_Logout(t *testing.T) {
	env := newAuthTestEnv(t)
	secret, _ := GenerateSecret()
	env.seedJWTSecret(t, secret)

	service, err := NewAuthService(env.configs, env.tokens, "admin", "password")
	if err != nil {
		t.Fatalf("Failed to create auth service: %v", err)
	}

	loginResp, err := service.Login(context.Background(), "admin", "password", "test-client")
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}

	if err := service.Logout(context.Background(), loginResp.AccessToken, "test-client"); err != nil {
		t.Fatalf("Logout failed: %v", err)
	}

	// Logout 是按 token 字符串解析出 tokenID 后撤销, 这里走与登出相同的解析路径校验。
	claims, err := service.ValidateToken(context.Background(), loginResp.AccessToken)
	if err == nil {
		t.Errorf("ValidateToken should fail after logout, got claims=%+v", claims)
	}
}

// TestAuthService_ValidateToken 测试token验证功能
func TestAuthService_ValidateToken(t *testing.T) {
	env := newAuthTestEnv(t)
	secret, _ := GenerateSecret()
	env.seedJWTSecret(t, secret)

	service, err := NewAuthService(env.configs, env.tokens, "admin", "password")
	if err != nil {
		t.Fatalf("Failed to create auth service: %v", err)
	}

	loginResp, err := service.Login(context.Background(), "admin", "password", "test-client")
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}

	claims, err := service.ValidateToken(context.Background(), loginResp.AccessToken)
	if err != nil {
		t.Fatalf("Token validation failed: %v", err)
	}

	if claims.ClientID == "" {
		t.Error("ClientID should not be empty")
	}
}

// TestGenerateRandomString 测试随机字符串生成
func TestGenerateRandomString(t *testing.T) {
	// 正常路径应返回指定长度的非空字符串
	str, err := generateRandomString(32)
	if err != nil {
		t.Fatalf("generateRandomString failed: %v", err)
	}
	if len(str) != 32 {
		t.Errorf("expected length 32, got %d", len(str))
	}
	if str == "" {
		t.Error("expected non-empty string")
	}

	// 两次生成应该不同
	str2, err := generateRandomString(32)
	if err != nil {
		t.Fatalf("generateRandomString failed: %v", err)
	}
	if str == str2 {
		t.Error("two random strings should not be equal")
	}
}

// TestAuthService_RefreshTokenKeepsSessionID 刷新令牌必须沿用原会话 ID，
// 不能把 User-Agent 当成 clientID，否则同 UA 的不同会话会互相干扰。
func TestAuthService_RefreshTokenKeepsSessionID(t *testing.T) {
	env := newAuthTestEnv(t)
	secret, _ := GenerateSecret()
	env.seedJWTSecret(t, secret)

	service, err := NewAuthService(env.configs, env.tokens, "admin", "password")
	if err != nil {
		t.Fatalf("create auth service: %v", err)
	}

	ctx := context.Background()
	ua := "Mozilla/5.0 (Windows NT 10.0; Win64; x64) TestBrowser/1.0"
	loginResp, err := service.Login(ctx, "admin", "password", ua)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	oldClaims, err := service.ValidateToken(ctx, loginResp.AccessToken)
	if err != nil {
		t.Fatalf("validate old access token: %v", err)
	}

	refreshed, err := service.RefreshToken(ctx, loginResp.RefreshToken, ua)
	if err != nil {
		t.Fatalf("refresh token: %v", err)
	}
	newClaims, err := service.ValidateToken(ctx, refreshed.AccessToken)
	if err != nil {
		t.Fatalf("validate new access token: %v", err)
	}
	if newClaims.ClientID != oldClaims.ClientID {
		t.Errorf("session id changed after refresh: got %q want %q", newClaims.ClientID, oldClaims.ClientID)
	}
	if newClaims.ClientID == ua {
		t.Error("client id must not be the User-Agent string")
	}
	if refreshed.AccessToken == loginResp.AccessToken {
		t.Error("refresh must issue a new access token")
	}
	revoked, err := env.tokens.IsRevoked(ctx, loginResp.RefreshToken)
	if err != nil || !revoked {
		t.Errorf("old refresh token should be revoked, revoked=%v err=%v", revoked, err)
	}
}
