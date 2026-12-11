package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestPlaybackMediaRetriesCanceledBuildAndKeepsActiveFile(t *testing.T) {
	cache, _ := newValidationCache(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	key := PlaybackMediaKey{SongID: 1, Revision: 2, Session: "same-play"}
	firstCtx, cancelFirst := context.WithCancel(ctx)
	defer cancelFirst()
	started := make(chan struct{})
	stopping := make(chan struct{})
	finishCanceledBuild := sync.OnceFunc(func() { close(stopping) })
	defer finishCanceledBuild()
	done := make(chan error, 1)
	go func() {
		_, _, err := cache.AcquirePlaybackMedia(firstCtx, key, func(ctx context.Context) (string, error) {
			close(started)
			<-ctx.Done()
			<-stopping
			return "", ctx.Err()
		})
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first build did not start")
	}
	if _, _, err := cache.AcquirePlaybackMedia(ctx, key, nil); !errors.Is(err, ErrPlaybackMediaMissing) {
		t.Fatalf("probe during build returned %v", err)
	}
	cancelFirst()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled request returned %v", err)
		}
	case <-ctx.Done():
		t.Fatal("first request did not return")
	}

	path := filepath.Join(t.TempDir(), "ready.mp3")
	if err := os.WriteFile(path, []byte("test representation"), 0600); err != nil {
		t.Fatal(err)
	}
	go finishCanceledBuild()
	media, release, err := cache.AcquirePlaybackMedia(ctx, key, func(context.Context) (string, error) {
		return path, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if media.Path != path || media.ETag == "" {
		t.Errorf("unexpected representation %+v", media)
	}
	reused, releaseProbe, err := cache.AcquirePlaybackMedia(ctx, key, nil)
	if err != nil {
		release()
		t.Fatal(err)
	}
	if reused != media {
		t.Errorf("probe returned %+v instead of %+v", reused, media)
	}
	cache.Shutdown()
	release()
	if _, err := os.Stat(path); err != nil {
		t.Errorf("active file was removed on shutdown: %v", err)
	}
	releaseProbe()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected temporary file cleanup, got %v", err)
	}
}
