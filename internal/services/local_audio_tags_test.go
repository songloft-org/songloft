package services

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"songloft/internal/database"
	"songloft/internal/models"
)

func localAudioMoveFixture(t *testing.T) (*SongService, database.DB, string, []byte, LocalAudioTagPatch) {
	t.Helper()
	s, db, library := newLocalMetadataFixture(t)
	sample, err := os.ReadFile(filepath.Join("..", "..", "pkg", "tag", "testdata", "without_tags", "sample.mp3"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(library, "fetch"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(library, "fetch", "source.mp3"), sample, 0644); err != nil {
		t.Fatal(err)
	}
	publisher := "新发行商"
	return s, db, library, sample, LocalAudioTagPatch{Publisher: &publisher}
}

func TestMoveLocalAudioWithTagsRefusesUnsafeChanges(t *testing.T) {
	ctx := context.Background()
	for _, state := range []string{"already_indexed", "target_exists", "unsupported", "scan_in_progress"} {
		t.Run(state, func(t *testing.T) {
			s, db, library, original, tags := localAudioMoveFixture(t)
			source := filepath.Join(library, "fetch", "source.mp3")
			target := filepath.Join(library, "target.mp3")
			var existing []byte
			switch state {
			case "already_indexed":
				song := &models.Song{Title: "Indexed", Type: models.TypeLocal, FilePath: source}
				if err := db.SongRepository().Create(ctx, song); err != nil {
					t.Fatal(err)
				}
			case "target_exists":
				existing = []byte("occupied target")
				if err := os.WriteFile(target, existing, 0644); err != nil {
					t.Fatal(err)
				}
			case "unsupported":
				original = []byte("this file is not an MP3")
				if err := os.WriteFile(source, original, 0644); err != nil {
					t.Fatal(err)
				}
			case "scan_in_progress":
				if !s.scanProgressManager.Start() {
					t.Fatal("could not start scan state")
				}
			}
			result := s.MoveLocalAudioWithTags(ctx, "fetch/source.mp3", "target.mp3", tags)
			if result.State != state {
				t.Fatalf("got %+v, want %s", result, state)
			}
			if data, err := os.ReadFile(source); err != nil || !bytes.Equal(data, original) {
				t.Fatalf("source changed: %v", err)
			}
			data, err := os.ReadFile(target)
			if existing != nil && (err != nil || !bytes.Equal(data, existing)) ||
				existing == nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("target changed: %v", err)
			}
			if pending, err := filepath.Glob(filepath.Join(library, ".songloft-audio-*.tmp")); err != nil || len(pending) != 0 {
				t.Fatalf("staged files: %v, %v", pending, err)
			}
		})
	}
}

func TestMoveLocalAudioWithTagsRejectsSymlinkPaths(t *testing.T) {
	s, _, library, original, tags := localAudioMoveFixture(t)
	if err := os.Symlink(filepath.Join(library, "fetch"), filepath.Join(library, "alias")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join(library, "fetch", "source.mp3"), filepath.Join(library, "link.mp3")); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{
		{"alias/source.mp3", "target.mp3"},
		{"fetch/source.mp3", "alias/target.mp3"},
		{"link.mp3", "target.mp3"},
		{"fetch/../fetch/source.mp3", "target.mp3"},
	} {
		got := s.MoveLocalAudioWithTags(context.Background(), pair[0], pair[1], tags)
		if got.State != "invalid_request" && got.State != "unsupported" {
			t.Errorf("%q: unexpected result %+v", pair, got)
		}
	}
	if stamp, err := os.ReadFile(filepath.Join(library, "fetch", "source.mp3")); err != nil || !bytes.Equal(stamp, original) {
		t.Fatalf("source changed: %v", err)
	}
}

func TestMoveLocalAudioWithTagsPublishesOnlyOneConcurrentTarget(t *testing.T) {
	s, _, library, original, tags := localAudioMoveFixture(t)
	if err := os.WriteFile(filepath.Join(library, "fetch", "other.mp3"), original, 0644); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan LocalAudioMoveResult, 2)
	for _, path := range []string{"fetch/source.mp3", "fetch/other.mp3"} {
		wg.Go(func() {
			results <- s.MoveLocalAudioWithTags(context.Background(), path, "target.mp3", tags)
		})
	}
	wg.Wait()
	close(results)
	counts := make(map[string]int)
	for result := range results {
		counts[result.State]++
	}
	if counts["moved"] != 1 || counts["target_exists"] != 1 {
		t.Fatalf("unexpected results: %v", counts)
	}
	entries, err := os.ReadDir(filepath.Join(library, "fetch"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one source left: %v, %v", entries, err)
	}
}

func TestMoveLocalAudioWithTagsReportsRetainedSource(t *testing.T) {
	s, _, library, original, tags := localAudioMoveFixture(t)
	staging := filepath.Join(library, "fetch")
	probe := filepath.Join(staging, "probe")
	if err := os.WriteFile(probe, nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(staging, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(staging, 0755) })
	if err := os.Remove(probe); !errors.Is(err, os.ErrPermission) {
		t.Skipf("directory permissions do not prevent removal: %v", err)
	}
	got := s.MoveLocalAudioWithTags(context.Background(), "fetch/source.mp3", "target.mp3", tags)
	if got.State != "source_retained" || got.Path != "music://target.mp3" ||
		got.SourcePath != "music://fetch/source.mp3" || got.ScanReadyAt == nil || got.Detail == "" {
		t.Fatalf("unexpected result: %+v", got)
	}
	if data, err := os.ReadFile(filepath.Join(staging, "source.mp3")); err != nil || !bytes.Equal(data, original) {
		t.Fatalf("source changed: %v", err)
	}
	if info, err := os.Stat(filepath.Join(library, "target.mp3")); err != nil || info.Size() <= int64(len(original)) {
		t.Fatalf("tagged target was not published: %v, %v", info, err)
	}
}
