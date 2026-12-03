package services

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"songloft/internal/database"
	"songloft/internal/models"
)

// PlaylistSharePrefix 是分享 token 的固定前缀（与 sl_pat_ 个人令牌范式一致）。
const PlaylistSharePrefix = "sl_ps_"

var (
	ErrPlaylistShareNotFound = errors.New("playlist share not found, revoked or expired")
	ErrPlaylistShareScope    = errors.New("playlist share scope must be read or read_songs")
)

// PlaylistShareStore 分享链接存储接口。
type PlaylistShareStore interface {
	Create(ctx context.Context, share models.PlaylistShare, tokenHash string) error
	GetByHash(ctx context.Context, tokenHash string) (*models.PlaylistShare, error)
	GetByID(ctx context.Context, id string) (*models.PlaylistShare, error)
	ListByPlaylist(ctx context.Context, playlistID int64) ([]models.PlaylistShare, error)
	Revoke(ctx context.Context, id string, revokedAt time.Time) error
	RecordUse(ctx context.Context, id string, at time.Time) error
}

// PlaylistShareOwner 用于确认歌单存在且未隐藏。
type PlaylistShareOwner interface {
	GetByID(ctx context.Context, id int64) (*models.Playlist, error)
}

type PlaylistShareService struct {
	shares    PlaylistShareStore
	playlists PlaylistShareOwner
}

func NewPlaylistShareService(shares PlaylistShareStore, playlists PlaylistShareOwner) *PlaylistShareService {
	return &PlaylistShareService{shares: shares, playlists: playlists}
}

// Create 生成一条分享链接。明文 token 仅通过返回值返回一次，库里只存 SHA256。
func (s *PlaylistShareService) Create(ctx context.Context, playlistID int64, scope string, expiresAt *time.Time) (*models.PlaylistShare, string, error) {
	if scope != "read" && scope != "read_songs" {
		return nil, "", ErrPlaylistShareScope
	}
	if expiresAt != nil && !expiresAt.After(time.Now()) {
		return nil, "", errors.New("expires_at must be in the future")
	}
	if _, err := s.playlists.GetByID(ctx, playlistID); err != nil {
		return nil, "", err
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, "", fmt.Errorf("generate share token: %w", err)
	}
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return nil, "", fmt.Errorf("generate share id: %w", err)
	}

	raw := PlaylistSharePrefix + base64.RawURLEncoding.EncodeToString(secret)
	share := models.PlaylistShare{
		ID:         hex.EncodeToString(idBytes),
		PlaylistID: playlistID,
		Prefix:     raw[:len(PlaylistSharePrefix)+9],
		Scope:      scope,
		CreatedAt:  time.Now().UTC(),
		ExpiresAt:  expiresAt,
	}
	if err := s.shares.Create(ctx, share, hashPlaylistShareToken(raw)); err != nil {
		return nil, "", err
	}
	return &share, raw, nil
}

func hashPlaylistShareToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// Verify 校验 token。刻意不做任何缓存：每次都查库，撤销/过期立即生效。
// 隐藏歌单的分享一律视为不存在，不泄露歌单是否被隐藏。
func (s *PlaylistShareService) Verify(ctx context.Context, raw string) (*models.PlaylistShare, error) {
	if !strings.HasPrefix(raw, PlaylistSharePrefix) ||
		len(raw) != len(PlaylistSharePrefix)+43 {
		return nil, ErrPlaylistShareNotFound
	}
	share, err := s.shares.GetByHash(ctx, hashPlaylistShareToken(raw))
	if err != nil {
		if errors.Is(err, database.ErrNotFound) {
			return nil, ErrPlaylistShareNotFound
		}
		return nil, err
	}
	now := time.Now().UTC()
	if share.RevokedAt != nil || (share.ExpiresAt != nil && !share.ExpiresAt.After(now)) {
		return nil, ErrPlaylistShareNotFound
	}
	playlist, err := s.playlists.GetByID(ctx, share.PlaylistID)
	if err != nil || playlist.HasLabel(models.PlaylistLabelHidden) {
		return nil, ErrPlaylistShareNotFound
	}
	if err := s.shares.RecordUse(ctx, share.ID, now); err != nil {
		return nil, err
	}
	return share, nil
}

func (s *PlaylistShareService) List(ctx context.Context, playlistID int64) ([]models.PlaylistShare, error) {
	return s.shares.ListByPlaylist(ctx, playlistID)
}

func (s *PlaylistShareService) Revoke(ctx context.Context, id string) error {
	existing, err := s.shares.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, database.ErrNotFound) {
			return ErrPlaylistShareNotFound
		}
		return err
	}
	if existing.RevokedAt != nil {
		return ErrPlaylistShareNotFound
	}
	if err := s.shares.Revoke(ctx, id, time.Now().UTC()); err != nil {
		if errors.Is(err, database.ErrNotFound) {
			return ErrPlaylistShareNotFound
		}
		return err
	}
	return nil
}
