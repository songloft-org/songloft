package services

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/hanxi/tag"

	"songloft/internal/fileutil"
)

type LocalAudioTagPatch struct {
	Title     *string `json:"title"`
	Album     *string `json:"album"`
	Publisher *string `json:"publisher"`
}

type LocalAudioMoveResult struct {
	State       string     `json:"state"`
	Path        string     `json:"path,omitempty"`
	SourcePath  string     `json:"sourcePath,omitempty"`
	ScanReadyAt *time.Time `json:"scanReadyAt,omitempty"`
	Detail      string     `json:"detail,omitempty"`
}

func (p LocalAudioTagPatch) mp3Patch() (tag.MP3TagPatch, error) {
	var patch tag.MP3TagPatch
	for _, field := range []struct {
		name string
		from *string
		to   *string
	}{
		{"title", p.Title, &patch.Title},
		{"album", p.Album, &patch.Album},
		{"publisher", p.Publisher, &patch.Publisher},
	} {
		if field.from == nil {
			continue
		}
		value := *field.from
		if strings.TrimSpace(value) == "" || strings.ContainsRune(value, 0) || len(value) > 4096 {
			return patch, fmt.Errorf("%s must be non-blank text of at most 4096 UTF-8 bytes without NUL", field.name)
		}
		*field.to = value
	}
	if patch == (tag.MP3TagPatch{}) {
		return patch, errors.New("at least one audio tag is required")
	}
	return patch, nil
}

func localMP3Path(path string) (string, error) {
	relative := filepath.FromSlash(path)
	if strings.ContainsRune(path, '\\') || !filepath.IsLocal(relative) || filepath.Clean(relative) != relative ||
		!strings.EqualFold(filepath.Ext(relative), ".mp3") {
		return "", errors.New("expected a library-relative .mp3 path")
	}
	return relative, nil
}

func audioMoveFailure(state string, err error) LocalAudioMoveResult {
	return LocalAudioMoveResult{State: state, Detail: err.Error()}
}

// MoveLocalAudioWithTags edits one unindexed MP3 and publishes it at a new
// library-relative path. The library scanner remains responsible for indexing.
func (s *SongService) MoveLocalAudioWithTags(ctx context.Context, sourcePath, targetPath string, tags LocalAudioTagPatch) LocalAudioMoveResult {
	source, err := localMP3Path(sourcePath)
	if err != nil {
		return audioMoveFailure("invalid_request", err)
	}
	target, err := localMP3Path(targetPath)
	if err != nil {
		return audioMoveFailure("invalid_request", err)
	}
	if source == target {
		return audioMoveFailure("invalid_request", errors.New("source and target must be different"))
	}
	patch, err := tags.mp3Patch()
	if err != nil {
		return audioMoveFailure("invalid_request", err)
	}
	library, err := s.LocalLibraryRoot()
	if err != nil {
		return audioMoveFailure("error", err)
	}
	root, err := os.OpenRoot(library)
	if err != nil {
		return audioMoveFailure("error", err)
	}
	defer root.Close()
	if err := checkAudioMoveDirectories(root, source, target); err != nil {
		return audioMoveFailure("invalid_request", err)
	}
	if failure := s.checkAudioMovePaths(ctx, root, library, source, target); failure.State != "" {
		return failure
	}

	before, err := root.Lstat(source)
	if errors.Is(err, os.ErrNotExist) {
		return audioMoveFailure("source_not_found", err)
	}
	if err != nil {
		return audioMoveFailure("error", err)
	}
	if !before.Mode().IsRegular() {
		return audioMoveFailure("unsupported", errors.New("source must be a regular MP3 file"))
	}
	input, err := root.Open(source)
	if err != nil {
		return audioMoveFailure("error", err)
	}
	defer input.Close()
	if opened, err := input.Stat(); err != nil || !sameLocalFileInfo(opened, before) {
		return audioMoveFailure("source_changed", errors.New("source changed while opening"))
	}

	stage := filepath.Join(filepath.Dir(target), ".songloft-audio-"+rand.Text()+".tmp")
	output, err := root.OpenFile(stage, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return audioMoveFailure("error", err)
	}
	defer root.Remove(stage)
	defer output.Close()
	if err := tag.RewriteMP3Tags(input, localAudioWriter{ctx, output}, patch); err != nil {
		if errors.Is(err, tag.ErrUnsupportedWrite) {
			return audioMoveFailure("unsupported", err)
		}
		return audioMoveFailure("error", err)
	}
	if err := verifyAudioTagPatch(output, patch); err != nil {
		return audioMoveFailure("unsupported", err)
	}
	if err := output.Chmod(before.Mode().Perm()); err != nil {
		return audioMoveFailure("error", err)
	}
	if err := output.Sync(); err != nil {
		return audioMoveFailure("error", err)
	}
	staged, err := output.Stat()
	if err != nil {
		return audioMoveFailure("error", err)
	}
	if err := errors.Join(output.Close(), input.Close()); err != nil {
		return audioMoveFailure("error", err)
	}
	return s.commitLocalAudioMove(ctx, root, library, source, target, stage, before, staged)
}

type localAudioWriter struct {
	ctx context.Context
	io.Writer
}

func (w localAudioWriter) Write(data []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.Writer.Write(data)
}

func verifyAudioTagPatch(file *os.File, patch tag.MP3TagPatch) error {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	metadata, err := tag.ReadFrom(file)
	if err != nil {
		return err
	}
	publisher, _ := metadata.Raw()["TPUB"].(string)
	if metadata.FileType() != tag.MP3 || patch.Title != "" && metadata.Title() != patch.Title ||
		patch.Album != "" && metadata.Album() != patch.Album || patch.Publisher != "" && publisher != patch.Publisher {
		return errors.New("edited MP3 tags did not round-trip")
	}
	return nil
}

// A symlink within the root can alias the database path of an indexed song.
func checkAudioMoveDirectories(root *os.Root, source, target string) error {
	for _, path := range []string{source, target} {
		for dir := filepath.Dir(path); dir != "."; dir = filepath.Dir(dir) {
			info, err := root.Lstat(dir)
			if err != nil {
				return err
			}
			if !info.IsDir() {
				return errors.New("source and destination parents must be physical directories")
			}
		}
	}
	return nil
}

func (s *SongService) checkAudioMovePaths(ctx context.Context, root *os.Root, library, source, target string) LocalAudioMoveResult {
	for _, path := range []string{source, target} {
		count, err := s.songs.CountSongsByFilePath(ctx, filepath.Join(library, path))
		if err != nil {
			return audioMoveFailure("error", err)
		}
		if count != 0 {
			return audioMoveFailure("already_indexed", errors.New("source or destination is referenced by the library"))
		}
	}
	if _, err := root.Lstat(target); err == nil {
		return audioMoveFailure("target_exists", os.ErrExist)
	} else if !errors.Is(err, os.ErrNotExist) {
		return audioMoveFailure("error", err)
	}
	return LocalAudioMoveResult{}
}

func (s *SongService) commitLocalAudioMove(ctx context.Context, root *os.Root, library, source, target, stage string,
	before, staged os.FileInfo) LocalAudioMoveResult {
	s.localWriteMu.Lock()
	defer s.localWriteMu.Unlock()
	if s.scanBlocksLocalWrite() {
		return audioMoveFailure("scan_in_progress", errors.New("a library scan is in progress"))
	}
	if current, err := s.LocalLibraryRoot(); err != nil || current != library {
		return audioMoveFailure("source_changed", errors.New("the music directory changed"))
	}
	pinnedRoot, pinnedErr := root.Stat(".")
	currentRoot, rootErr := os.Stat(library)
	if pinnedErr != nil || rootErr != nil || !os.SameFile(pinnedRoot, currentRoot) {
		return audioMoveFailure("source_changed", errors.New("the music directory was replaced"))
	}
	if err := checkAudioMoveDirectories(root, source, target); err != nil {
		return audioMoveFailure("source_changed", err)
	}
	if failure := s.checkAudioMovePaths(ctx, root, library, source, target); failure.State != "" {
		return failure
	}
	if current, err := root.Lstat(source); err != nil || !sameLocalFileInfo(current, before) {
		return audioMoveFailure("source_changed", errors.New("source changed before publication"))
	}
	if current, err := root.Lstat(stage); err != nil || !sameLocalFileInfo(current, staged) {
		return audioMoveFailure("error", errors.New("staged MP3 changed before publication"))
	}
	if err := ctx.Err(); err != nil {
		return audioMoveFailure("error", err)
	}

	// After publication begins, finish it even if the caller cancels.
	if err := fileutil.PublishSiblingExclusive(root, stage, target); err != nil {
		if errors.Is(err, os.ErrExist) {
			return audioMoveFailure("target_exists", err)
		}
		return audioMoveFailure("error", err)
	}
	result := LocalAudioMoveResult{State: "source_retained", Path: "music://" + filepath.ToSlash(target),
		SourcePath: "music://" + filepath.ToSlash(source)}
	if current, err := root.Lstat(target); err != nil || !sameLocalFileInfo(current, staged) {
		result.Detail = "destination changed after publication"
		return result
	}
	// Round up to a timestamp JavaScript Date can represent without firing early.
	ready := staged.ModTime().Add(fileStabilityThreshold + time.Millisecond).Truncate(time.Millisecond).UTC()
	result.ScanReadyAt = &ready

	if current, err := root.Lstat(source); err == nil && sameLocalFileInfo(current, before) {
		if err := root.Remove(source); err != nil && !errors.Is(err, os.ErrNotExist) {
			result.Detail = err.Error()
			return result
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		result.Detail = "source changed after publication"
		return result
	}
	result.State = "moved"
	result.SourcePath = ""
	return result
}
