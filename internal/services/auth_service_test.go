package services

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"songloft/internal/database"
	"songloft/internal/database/testutil"
	"songloft/internal/models"
)

// authTestEnv 把 :memory: SQLite 下 auth 测试需要的两个仓储打包好。
type authTestEnv struct {
	db      database.DB
	configs *database.ConfigRepository
	tokens  *database.TokenRepository
}

func newAuthTestEnv(t *testing.T) *authTestEnv {
	t.Helper()
	mdb := testutil.OpenMemoryDB(t)
	return &authTestEnv{
		db:      mdb,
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

	service, err := NewAuthService(env.db, "admin", "password")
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

	service, err := NewAuthService(env.db, "admin", "password")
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

	service, err := NewAuthService(env.db, "admin", "password")
	if err != nil {
		t.Fatalf("Failed to create auth service: %v", err)
	}

	loginResp, err := service.Login(context.Background(), "admin", "password", "test-client")
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}

	claims, err := service.ValidateToken(context.Background(), loginResp.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Logout(context.Background(), loginResp.AccessToken, claims.ClientID); err != nil {
		t.Fatalf("Logout failed: %v", err)
	}

	// Logout 是按 token 字符串解析出 tokenID 后撤销, 这里走与登出相同的解析路径校验。
	claims, err = service.ValidateToken(context.Background(), loginResp.AccessToken)
	if err == nil {
		t.Errorf("ValidateToken should fail after logout, got claims=%+v", claims)
	}
}

// TestAuthService_ValidateToken 测试token验证功能
func TestAuthService_ValidateToken(t *testing.T) {
	env := newAuthTestEnv(t)
	secret, _ := GenerateSecret()
	env.seedJWTSecret(t, secret)

	service, err := NewAuthService(env.db, "admin", "password")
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

func TestRefreshKeepsIndependentSessionIDs(t *testing.T) {
	env := newAuthTestEnv(t)
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	env.seedJWTSecret(t, secret)
	auth, err := NewAuthService(env.db, "admin", "password")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(auth.Close)
	ctx := context.Background()
	sessionIDs := map[string]bool{}
	for range 2 {
		login, err := auth.Login(ctx, "admin", "password", "same player version")
		if err != nil {
			t.Fatal(err)
		}
		before, err := auth.ValidateToken(ctx, login.AccessToken)
		if err != nil {
			t.Fatal(err)
		}
		refreshed, err := auth.RefreshToken(ctx, login.RefreshToken, "updated player version")
		if err != nil {
			t.Fatal(err)
		}
		after, err := auth.ValidateToken(ctx, refreshed.AccessToken)
		if err != nil {
			t.Fatal(err)
		}
		if before.ClientID != after.ClientID || sessionIDs[after.ClientID] {
			t.Fatal("refresh changed or shared the session ID")
		}
		sessionIDs[after.ClientID] = true
	}
}

func TestRefreshMigratesLegacySession(t *testing.T) {
	env := newAuthTestEnv(t)
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	env.seedJWTSecret(t, secret)
	auth, err := NewAuthService(env.db, "admin", "password")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(auth.Close)
	ctx := context.Background()

	for _, legacyID := range []string{"", "legacy player version"} {
		token, expiresAt, err := auth.generateToken(legacyID, "refresh", time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if err := env.tokens.Create(ctx, &models.AuthToken{
			TokenID: token, TokenType: "refresh", ExpiresAt: expiresAt, CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		refreshed, err := auth.RefreshToken(ctx, token, "player")
		if err != nil {
			t.Fatal(err)
		}
		before, err := auth.ValidateToken(ctx, refreshed.AccessToken)
		if err != nil || !isGeneratedClientID(before.ClientID) {
			t.Fatalf("legacy refresh did not generate a valid session ID: %v", err)
		}
		again, err := auth.RefreshToken(ctx, refreshed.RefreshToken, "player")
		if err != nil {
			t.Fatal(err)
		}
		after, err := auth.ValidateToken(ctx, again.AccessToken)
		if err != nil || after.ClientID != before.ClientID {
			t.Fatalf("migrated session ID changed on next refresh: %v", err)
		}
	}
}

func TestRefreshRollsBackAndConsumesOnce(t *testing.T) {
	ctx := context.Background()
	db, err := database.Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ConfigRepository().Set(ctx, &models.Config{Key: "jwt_secret", Value: secret}); err != nil {
		t.Fatal(err)
	}
	auth, err := NewAuthService(db, "admin", "password")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(auth.Close)
	login, err := auth.Login(ctx, "admin", "password", "player")
	if err != nil {
		t.Fatal(err)
	}

	// Fail the second insert to check rollback of both the first insert and token consumption.
	if _, err := db.DB().ExecContext(ctx, `CREATE TRIGGER fail_refresh_insert BEFORE INSERT ON auth_tokens
		WHEN NEW.token_type = 'refresh' BEGIN SELECT RAISE(ABORT, 'test refresh insert failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.RefreshToken(ctx, login.RefreshToken, "player"); err == nil || errors.Is(err, ErrInvalidRefreshToken) {
		t.Fatal("expected a retryable database failure")
	}
	if _, total, err := auth.ListActiveTokens(ctx, nil); err != nil || total != 2 {
		t.Fatalf("rollback left %d active tokens, error %v", total, err)
	}
	if _, err := db.DB().ExecContext(ctx, "DROP TRIGGER fail_refresh_insert"); err != nil {
		t.Fatal(err)
	}

	results := make(chan error, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			_, err := auth.RefreshToken(ctx, login.RefreshToken, "player")
			results <- err
		}()
	}
	close(start)
	var successes int
	for range 2 {
		err := <-results
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrInvalidRefreshToken):
		default:
			t.Fatalf("unexpected concurrent refresh error: %v", err)
		}
	}
	if successes != 1 {
		t.Fatalf("refresh succeeded %d times, want one", successes)
	}
}

func TestLogoutRejectsRotatedTokensFromSameSession(t *testing.T) {
	env := newAuthTestEnv(t)
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	env.seedJWTSecret(t, secret)
	auth, err := NewAuthService(env.db, "admin", "password")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(auth.Close)
	ctx := context.Background()
	login, err := auth.Login(ctx, "admin", "password", "player")
	if err != nil {
		t.Fatal(err)
	}
	other, err := auth.Login(ctx, "admin", "password", "player")
	if err != nil {
		t.Fatal(err)
	}
	claims, err := auth.ValidateToken(ctx, login.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := auth.RefreshToken(ctx, login.RefreshToken, "player")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := auth.ValidateToken(ctx, rotated.AccessToken); err != nil {
		t.Fatal(err)
	}
	if err := auth.Logout(ctx, login.AccessToken, claims.ClientID); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.ValidateToken(ctx, rotated.AccessToken); err == nil {
		t.Fatal("logout left a cached access token from the same session valid")
	}
	if _, err := auth.RefreshToken(ctx, rotated.RefreshToken, "player"); !errors.Is(err, ErrInvalidRefreshToken) {
		t.Fatalf("refresh after logout: %v", err)
	}
	if _, err := auth.RefreshToken(ctx, other.RefreshToken, "player"); err != nil {
		t.Fatalf("logout affected another session: %v", err)
	}
}

func TestLogoutKeepsSeparateLegacyTokenPairs(t *testing.T) {
	env := newAuthTestEnv(t)
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	env.seedJWTSecret(t, secret)
	auth, err := NewAuthService(env.db, "admin", "password")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(auth.Close)
	ctx := context.Background()
	const oldSessionID = "legacy player metadata"
	createPair := func(createdAt time.Time) (access, refresh string) {
		t.Helper()
		for _, item := range []struct {
			kind string
			dest *string
		}{{"access", &access}, {"refresh", &refresh}} {
			token, expiry, err := auth.generateToken(oldSessionID, item.kind, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			if err = env.tokens.Create(ctx, &models.AuthToken{
				TokenID: token, TokenType: item.kind, ClientInfo: "same player",
				CreatedAt: createdAt, ExpiresAt: expiry,
			}); err != nil {
				t.Fatal(err)
			}
			*item.dest = token
		}
		return access, refresh
	}
	now := time.Now()
	firstAccess, firstRefresh := createPair(now)
	_, otherRefresh := createPair(now.Add(-time.Second))

	if err := auth.Logout(ctx, firstAccess, oldSessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.RefreshToken(ctx, firstRefresh, "player"); !errors.Is(err, ErrInvalidRefreshToken) {
		t.Fatalf("matching legacy refresh after logout: %v", err)
	}
	if _, err := auth.RefreshToken(ctx, otherRefresh, "player"); err != nil {
		t.Fatalf("another legacy pair sharing the old ID was affected: %v", err)
	}
}
