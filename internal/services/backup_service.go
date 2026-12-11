package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"path/filepath"
	"strings"
	"time"

	"songloft/internal/database"
	"songloft/internal/models"
)

var ErrInvalidBackupMusicPath = errors.New("旧曲库目录格式无效")

// BackupService 歌单备份还原服务
type BackupService struct {
	db           *database.DB
	getMusicPath func() string
}

// NewBackupService 创建备份服务
func NewBackupService(db database.DB) *BackupService {
	return &BackupService{db: &db}
}

// SetMusicPathProvider supplies the current target library root for cross-folder restore.
func (s *BackupService) SetMusicPathProvider(getMusicPath func() string) {
	s.getMusicPath = getMusicPath
}

func (s *BackupService) musicRoot() string {
	if s.getMusicPath != nil {
		if root := s.getMusicPath(); root != "" {
			absolute, err := filepath.Abs(root)
			if err == nil {
				return absolute
			}
		}
	}
	return ""
}

// Export 导出所有歌单及其歌曲元数据
func (s *BackupService) Export(ctx context.Context) (*models.BackupData, error) {
	backup := &models.BackupData{
		Version:    models.BackupVersion,
		ExportedAt: time.Now(),
		Playlists:  []models.BackupPlaylist{},
	}
	err := s.visitBackupPlaylists(ctx, func(playlist models.BackupPlaylist) error {
		backup.Playlists = append(backup.Playlists, playlist)
		return nil
	})
	if err != nil {
		return nil, err
	}
	backup.Tags, err = s.backupTags(ctx)
	if err != nil {
		return nil, err
	}
	return backup, nil
}

// WriteExport emits JSON incrementally. It retains the metadata for one playlist at a time.
func (s *BackupService) WriteExport(ctx context.Context, w io.Writer) error {
	enc := json.NewEncoder(w)
	if _, err := fmt.Fprintf(w, `{"version":%d,"exported_at":`, models.BackupVersion); err != nil {
		return err
	}
	if err := enc.Encode(time.Now()); err != nil {
		return err
	}
	if _, err := io.WriteString(w, `,"playlists":[`); err != nil {
		return err
	}

	first := true
	err := s.visitBackupPlaylists(ctx, func(playlist models.BackupPlaylist) error {
		if !first {
			if _, err := io.WriteString(w, ","); err != nil {
				return err
			}
		}
		first = false
		// Encode playlist metadata and each song independently.
		header, err := json.Marshal(struct {
			models.BackupPlaylist
			Songs []models.BackupSong `json:"songs,omitempty"`
		}{BackupPlaylist: playlist})
		if err != nil {
			return err
		}
		if _, err := w.Write(header[:len(header)-1]); err != nil {
			return err
		}
		if _, err := io.WriteString(w, `,"songs":[`); err != nil {
			return err
		}
		for i, song := range playlist.Songs {
			if i > 0 {
				if _, err := io.WriteString(w, ","); err != nil {
					return err
				}
			}
			if err := enc.Encode(song); err != nil {
				return err
			}
		}
		_, err = io.WriteString(w, "]}")
		return err
	})
	if err != nil {
		return err
	}
	tags, err := s.backupTags(ctx)
	if err != nil {
		return err
	}
	if len(tags) > 0 {
		if _, err := io.WriteString(w, `],"tags":`); err != nil {
			return err
		}
		if err := enc.Encode(tags); err != nil {
			return err
		}
		_, err = io.WriteString(w, "}\n")
		return err
	}
	_, err = io.WriteString(w, "]}\n")
	return err
}

func (s *BackupService) visitBackupPlaylists(ctx context.Context, visit func(models.BackupPlaylist) error) error {
	db := *s.db
	musicRoot := s.musicRoot()
	playlists, err := db.PlaylistRepository().List(ctx, &database.PlaylistFilter{
		Limit: 0,
	})
	if err != nil {
		return fmt.Errorf("list playlists: %w", err)
	}

	for _, p := range playlists {
		songs, err := db.PlaylistSongRepository().GetSongs(ctx, p.ID)
		if err != nil {
			return fmt.Errorf("get songs for playlist %q: %w", p.Name, err)
		}

		backupSongs := make([]models.BackupSong, 0, len(songs))
		for _, song := range songs {
			bs := songToBackup(song)
			if musicRoot != "" && song.Type == models.TypeLocal && song.CueSourcePath == "" {
				bs.RelativePath = libraryRelativePath(musicRoot, song.FilePath)
			}
			tags, err := db.SongTagRepository().GetBySongID(ctx, song.ID)
			if err != nil {
				return err
			}
			for _, tag := range tags {
				bs.TagIDs = append(bs.TagIDs, tag.ID)
			}
			backupSongs = append(backupSongs, bs)
		}

		labels := []string{}
		tagIDs := []int64{}
		for _, label := range p.Labels {
			if id, ok := models.ParsePlaylistTagLabel(label); ok {
				tagIDs = append(tagIDs, id)
			} else if !strings.HasPrefix(label, "tag:") {
				labels = append(labels, label)
			}
		}

		if err := visit(models.BackupPlaylist{
			Name:        p.Name,
			Type:        p.Type,
			Description: p.Description,
			Labels:      labels,
			Songs:       backupSongs,
			TagIDs:      tagIDs,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *BackupService) backupTags(ctx context.Context) ([]models.BackupTag, error) {
	tags, err := (*s.db).SongTagRepository().List(ctx, "", "id", "asc", 0, 0)
	if err != nil {
		return nil, err
	}
	definitions := make([]models.BackupTag, 0, len(tags))
	for _, tag := range tags {
		definitions = append(definitions, models.BackupTag{ID: tag.ID, Name: tag.Name, Color: tag.Color})
	}
	return definitions, nil
}

// Import 从备份数据导入歌单，同名歌单合并歌曲
func (s *BackupService) Import(ctx context.Context, data *models.BackupData) (*models.ImportResult, error) {
	return s.ImportFromMusicPath(ctx, data, "")
}

// ImportFromMusicPath restores a backup using an optional explicit source root.
func (s *BackupService) ImportFromMusicPath(ctx context.Context, data *models.BackupData, sourceMusicPath string) (*models.ImportResult, error) {
	if data.Version != 1 && data.Version != models.BackupVersion {
		return nil, fmt.Errorf("不支持的备份版本: %d", data.Version)
	}
	source, err := parseBackupSourceRoot(sourceMusicPath)
	if err != nil {
		return nil, err
	}

	result := &models.ImportResult{}

	err = (*s.db).RunInTx(ctx, func(ctx context.Context, uow *database.UnitOfWork) error {
		tagMap := make(map[int64]int64)
		if data.Version >= 2 {
			for _, tag := range data.Tags {
				if tag.ID <= 0 || tagMap[tag.ID] != 0 {
					return fmt.Errorf("invalid backup tag ID: %d", tag.ID)
				}
				if err := validateTagName(tag.Name); err != nil {
					return err
				}
				existing, err := uow.SongTags.GetByName(ctx, tag.Name)
				if err == nil {
					tagMap[tag.ID] = existing.ID
					continue
				}
				if !errors.Is(err, database.ErrNotFound) {
					return err
				}
				id, err := uow.SongTags.Create(ctx, tag.Name, tag.Color)
				if err != nil {
					return err
				}
				tagMap[tag.ID] = id
			}
		}
		localPaths, err := uow.Songs.ListLocalPaths(ctx)
		if err != nil {
			return fmt.Errorf("load local paths: %w", err)
		}

		local := localSongs{byPath: localPaths, musicRoot: s.musicRoot(), source: source}
		for _, bp := range data.Playlists {
			if err := s.importPlaylist(ctx, uow, &bp, &local, result, tagMap); err != nil {
				return fmt.Errorf("import playlist %q: %w", bp.Name, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *BackupService) importPlaylist(
	ctx context.Context,
	uow *database.UnitOfWork,
	bp *models.BackupPlaylist,
	local *localSongs,
	result *models.ImportResult,
	tagMap map[int64]int64,
) error {
	songIDs := make([]int64, 0, len(bp.Songs))
	for _, bs := range bp.Songs {
		songID, err := s.matchOrCreateSong(ctx, uow, &bs, local, result)
		if err != nil {
			return err
		}
		if songID > 0 {
			songIDs = append(songIDs, songID)
			for _, oldID := range bs.TagIDs {
				if id := tagMap[oldID]; id > 0 {
					if err := uow.SongTags.LinkSongTag(ctx, songID, id); err != nil {
						return err
					}
				}
			}
		}
	}

	playlistID, err := s.findOrCreatePlaylist(ctx, uow, bp, result)
	if err != nil {
		return err
	}
	if len(bp.TagIDs) > 0 {
		existing, err := uow.SongTags.GetByPlaylistID(ctx, playlistID)
		if err != nil {
			return err
		}
		ids := make([]int64, 0, len(existing)+len(bp.TagIDs))
		for _, tag := range existing {
			ids = append(ids, tag.ID)
		}
		for _, oldID := range bp.TagIDs {
			if id := tagMap[oldID]; id > 0 {
				ids = append(ids, id)
			}
		}
		if err := uow.SongTags.SetPlaylistTags(ctx, playlistID, ids); err != nil {
			return err
		}
	}

	existingCount, err := uow.PlaylistSongs.CountSongs(ctx, playlistID)
	if err != nil {
		return fmt.Errorf("count existing songs: %w", err)
	}
	nextPos := existingCount + 1

	for _, songID := range songIDs {
		inserted, err := uow.PlaylistSongs.AddSongIgnore(ctx, playlistID, songID, nextPos)
		if err != nil {
			return fmt.Errorf("add song %d to playlist: %w", songID, err)
		}
		if inserted {
			nextPos++
		} else {
			result.SongsSkipped++
		}
	}

	return nil
}

func (s *BackupService) matchOrCreateSong(
	ctx context.Context,
	uow *database.UnitOfWork,
	bs *models.BackupSong,
	local *localSongs,
	result *models.ImportResult,
) (int64, error) {
	switch bs.Type {
	case models.TypeLocal:
		if songID, ok := local.find(bs); ok {
			result.SongsMatched++
			return songID, nil
		}
		result.SongsSkipped++
		slog.Debug("跳过本地歌曲（未能确认匹配）", "file_path", bs.FilePath)
		return 0, nil

	case models.TypeRemote, models.TypeRadio:
		song := backupToSong(bs)
		// 先查找是否已存在
		existed := false
		if bs.PluginEntryPath != "" && bs.DedupKey != "" {
			_, err := uow.Songs.FindByDedupKey(ctx, bs.PluginEntryPath, bs.DedupKey)
			if err != nil && !errors.Is(err, database.ErrNotFound) {
				return 0, err
			}
			existed = err == nil
		}
		if err := uow.Songs.UpsertRemote(ctx, song); err != nil {
			return 0, fmt.Errorf("导入歌曲 %q: %w", bs.Title, err)
		}
		if existed {
			result.SongsMatched++
		} else {
			result.SongsCreated++
		}
		return song.ID, nil

	default:
		slog.Warn("跳过未知类型歌曲", "type", bs.Type, "title", bs.Title)
		return 0, nil
	}
}

func (s *BackupService) findOrCreatePlaylist(
	ctx context.Context,
	uow *database.UnitOfWork,
	bp *models.BackupPlaylist,
	result *models.ImportResult,
) (int64, error) {
	existing, err := uow.Playlists.FindByName(ctx, bp.Name)
	if err == nil {
		result.PlaylistsMerged++
		return existing.ID, nil
	}
	if err != database.ErrNotFound {
		return 0, fmt.Errorf("find playlist by name: %w", err)
	}

	labels := bp.Labels
	if labels == nil {
		labels = []string{}
	}
	// 不创建新的 built_in 歌单
	filtered := make([]string, 0, len(labels))
	for _, l := range labels {
		if l != models.PlaylistLabelBuiltIn && !strings.HasPrefix(l, "tag:") {
			filtered = append(filtered, l)
		}
	}

	playlist := &models.Playlist{
		Name:        bp.Name,
		Type:        bp.Type,
		Description: bp.Description,
		Labels:      filtered,
	}
	if err := uow.Playlists.Create(ctx, playlist); err != nil {
		return 0, fmt.Errorf("create playlist: %w", err)
	}
	result.PlaylistsCreated++
	return playlist.ID, nil
}

func songToBackup(s *models.Song) models.BackupSong {
	return models.BackupSong{
		Type:            s.Type,
		Title:           s.Title,
		Artist:          s.Artist,
		Album:           s.Album,
		Duration:        s.Duration,
		FilePath:        s.FilePath,
		URL:             s.URL,
		CoverURL:        s.CoverURL,
		FileSize:        s.FileSize,
		Format:          s.Format,
		BitRate:         s.BitRate,
		SampleRate:      s.SampleRate,
		IsLive:          s.IsLive,
		IsVideo:         s.IsVideo,
		RadioMode:       s.RadioMode,
		BypassCache:     s.BypassCache,
		PluginEntryPath: s.PluginEntryPath,
		SourceData:      s.SourceData,
		DedupKey:        s.DedupKey,
	}
}

func backupToSong(bs *models.BackupSong) *models.Song {
	mode := bs.RadioMode
	if bs.Type != models.TypeRadio || !mode.ValidForSource(bs.URL) {
		mode = models.RadioModeAuto
	}
	song := &models.Song{
		Type:            bs.Type,
		Title:           bs.Title,
		Artist:          bs.Artist,
		Album:           bs.Album,
		Duration:        bs.Duration,
		FilePath:        bs.FilePath,
		URL:             bs.URL,
		CoverURL:        bs.CoverURL,
		FileSize:        bs.FileSize,
		Format:          bs.Format,
		BitRate:         bs.BitRate,
		SampleRate:      bs.SampleRate,
		IsLive:          bs.IsLive,
		IsVideo:         bs.IsVideo && mode != models.RadioModeAudioOnly,
		RadioMode:       mode,
		PluginEntryPath: bs.PluginEntryPath,
		SourceData:      bs.SourceData,
		DedupKey:        bs.DedupKey,
	}
	song.BypassCache = bs.BypassCache && song.SupportsCacheBypass()
	song.ApplyCacheBypass()
	return song
}

type localSongs struct {
	byPath     map[string]database.LocalPathInfo
	musicRoot  string
	source     backupSourceRoot
	byRelative map[string]database.LocalPathInfo
}

func libraryRelativePath(root, filePath string) string {
	if filePath == "" {
		return ""
	}
	absolutePath, err := filepath.Abs(filePath)
	if err != nil {
		return ""
	}
	relative, err := filepath.Rel(root, absolutePath)
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		return ""
	}
	return filepath.ToSlash(relative)
}

func (l *localSongs) indexRelativePaths() {
	l.byRelative = make(map[string]database.LocalPathInfo)
	for filePath, info := range l.byPath {
		relative := libraryRelativePath(l.musicRoot, filePath)
		if relative == "" {
			continue
		}
		if _, exists := l.byRelative[relative]; exists {
			// Different database paths can resolve to the same relative path.
			info = database.LocalPathInfo{}
		}
		l.byRelative[relative] = info
	}
}

func (l *localSongs) find(song *models.BackupSong) (int64, bool) {
	if info, ok := l.byPath[song.FilePath]; ok {
		return info.SongID, true
	}
	if l.musicRoot == "" || song.FileSize <= 0 || song.Duration <= 0 {
		return 0, false
	}
	relative := song.RelativePath
	if l.source.prefix != "" {
		relative = l.source.relativePath(song.FilePath)
	}
	if relative == "." || !fs.ValidPath(relative) {
		return 0, false
	}
	if l.byRelative == nil {
		l.indexRelativePaths()
	}
	info := l.byRelative[relative]
	if info.SongID > 0 && info.FileSize == song.FileSize && info.Duration > 0 && math.Abs(info.Duration-song.Duration) < 1 {
		return info.SongID, true
	}
	return 0, false
}

type backupSourceRoot struct {
	prefix  string
	windows bool
}

func parseBackupSourceRoot(root string) (backupSourceRoot, error) {
	if root == "" {
		return backupSourceRoot{}, nil
	}
	// The source path follows the source machine's conventions.
	drive := hasBackupDrive(root)
	windows := drive || strings.HasPrefix(root, `\\`) || strings.HasPrefix(root, "//") ||
		(!strings.Contains(root, "/") && strings.Contains(root, `\`))
	if windows {
		root = strings.ReplaceAll(root, `\`, "/")
	}
	if strings.ContainsRune(root, 0) || (drive && (len(root) < 3 || root[2] != '/')) {
		return backupSourceRoot{}, ErrInvalidBackupMusicPath
	}
	root = strings.TrimRight(root, "/")
	return backupSourceRoot{prefix: strings.TrimPrefix(root, "./") + "/", windows: windows}, nil
}

func hasBackupDrive(name string) bool {
	return len(name) >= 2 && name[1] == ':' &&
		((name[0] >= 'A' && name[0] <= 'Z') || (name[0] >= 'a' && name[0] <= 'z'))
}

func (r backupSourceRoot) relativePath(filePath string) string {
	if r.windows {
		filePath = strings.ReplaceAll(filePath, `\`, "/")
	}
	if r.prefix == "./" {
		if hasBackupDrive(filePath) || strings.HasPrefix(filePath, `\\`) {
			return ""
		}
		return strings.TrimPrefix(filePath, "./")
	}
	relative, ok := strings.CutPrefix(strings.TrimPrefix(filePath, "./"), r.prefix)
	if !ok {
		return ""
	}
	return relative
}
