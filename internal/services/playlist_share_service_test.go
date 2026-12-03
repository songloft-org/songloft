package services

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"songloft/internal/database"
	"songloft/internal/database/testutil"
	"songloft/internal/models"
)

func newShareTestEnv(t *testing.T) (*PlaylistShareService, *PlaylistService, *database.SQLiteDB) {
	t.Helper()
	db := testutil.OpenMemoryDB(t)
	playlists := NewPlaylistService(db.PlaylistRepository(), db.PlaylistSongRepository(), db.SongRepository(), nil)
	return NewPlaylistShareService(db.PlaylistShareRepository(), playlists), playlists, db
}

func TestPlaylistShareCreateVerifyRevoke(t *testing.T) {
	ctx := context.Background()
	svc, playlists, db := newShareTestEnv(t)
	playlist := &models.Playlist{Type: models.PlaylistTypeNormal, Name: "分享歌单"}
	if err := playlists.Create(ctx, playlist); err != nil {
		t.Fatalf("create playlist: %v", err)
	}

	share, token, err := svc.Create(ctx, playlist.ID, "read_songs", nil)
	if err != nil {
		t.Fatalf("create share: %v", err)
	}
	if !strings.HasPrefix(token, PlaylistSharePrefix) || len(token) != len(PlaylistSharePrefix)+43 {
		t.Fatalf("unexpected token: %q", token)
	}
	if share.Prefix != token[:15] || share.ID == "" {
		t.Fatalf("unexpected share record: %+v", share)
	}
	// 库里只能查到哈希，不能存明文。
	if _, err := db.PlaylistShareRepository().GetByHash(ctx, hashPlaylistShareToken(token)); err != nil {
		t.Fatalf("get by hash: %v", err)
	}
	if _, err := db.PlaylistShareRepository().GetByHash(ctx, token); !errors.Is(err, database.ErrNotFound) {
		t.Fatalf("raw token must not be stored, got %v", err)
	}

	verified, err := svc.Verify(ctx, token)
	if err != nil || verified.ID != share.ID {
		t.Fatalf("verify: %+v, %v", verified, err)
	}
	listed, err := svc.List(ctx, playlist.ID)
	if err != nil || len(listed) != 1 || listed[0].ViewCount != 1 {
		t.Fatalf("list after verify: %+v, %v", listed, err)
	}
	if err := svc.Revoke(ctx, share.ID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	// 撤销立即生效（无缓存）。
	if _, err := svc.Verify(ctx, token); !errors.Is(err, ErrPlaylistShareNotFound) {
		t.Fatalf("revoked token still valid: %v", err)
	}
	if err := svc.Revoke(ctx, share.ID); err == nil {
		t.Fatal("duplicate revoke should fail")
	}
}

func TestPlaylistShareVerifyRejectsInvalid(t *testing.T) {
	ctx := context.Background()
	svc, playlists, _ := newShareTestEnv(t)
	playlist := &models.Playlist{Type: models.PlaylistTypeNormal, Name: "普通歌单"}
	if err := playlists.Create(ctx, playlist); err != nil {
		t.Fatalf("create playlist: %v", err)
	}
	if _, _, err := svc.Create(ctx, playlist.ID, "write", nil); !errors.Is(err, ErrPlaylistShareScope) {
		t.Fatalf("bad scope: %v", err)
	}

	expired := time.Now().Add(-time.Hour).UTC()
	if _, _, err := svc.Create(ctx, playlist.ID, "read", &expired); err == nil {
		t.Fatal("past expires_at should fail")
	}

	if _, _, err := svc.Create(ctx, playlist.ID, "read", nil); err != nil {
		t.Fatalf("create: %v", err)
	}
	malformed := []string{"", "sl_ps_short", strings.Repeat("x", 58)}
	for _, raw := range malformed {
		if _, err := svc.Verify(ctx, raw); !errors.Is(err, ErrPlaylistShareNotFound) {
			t.Fatalf("token %q should be invalid, got %v", raw, err)
		}
	}

	hidden := &models.Playlist{Type: models.PlaylistTypeNormal, Name: "隐藏歌单", Labels: []string{models.PlaylistLabelHidden}}
	if err := playlists.Create(ctx, hidden); err != nil {
		t.Fatalf("create hidden: %v", err)
	}
	_, hiddenToken, err := svc.Create(ctx, hidden.ID, "read", nil)
	if err != nil {
		t.Fatalf("create hidden share: %v", err)
	}
	if _, err := svc.Verify(ctx, hiddenToken); !errors.Is(err, ErrPlaylistShareNotFound) {
		t.Fatalf("hidden playlist share should be rejected: %v", err)
	}
}

func TestPlaylistShareExpires(t *testing.T) {
	ctx := context.Background()
	svc, playlists, db := newShareTestEnv(t)
	playlist := &models.Playlist{Type: models.PlaylistTypeNormal, Name: "临时分享"}
	if err := playlists.Create(ctx, playlist); err != nil {
		t.Fatalf("create playlist: %v", err)
	}
	_, token, err := svc.Create(ctx, playlist.ID, "read", nil)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	// 直接改库模拟时间流逝，避免依赖真实时钟。
	expiredAt := time.Now().Add(-time.Second).UTC()
	result, err := db.DB().ExecContext(ctx, `UPDATE playlist_shares SET expires_at = ?`, expiredAt)
	if err != nil {
		t.Fatalf("expire share: %v", err)
	}
	if n, _ := result.RowsAffected(); n != 1 {
		t.Fatalf("affected rows = %d", n)
	}
	if _, err := svc.Verify(ctx, token); !errors.Is(err, ErrPlaylistShareNotFound) {
		t.Fatalf("expired token should be rejected: %v", err)
	}
}
