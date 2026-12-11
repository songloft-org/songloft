package services

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"time"

	"songloft/internal/models"
)

const (
	MaxPlaybackMediaBytes = 128 << 20
	maxPlaybackMedia      = 6
	playbackMediaIdle     = 10 * time.Minute
	playbackMediaTimeout  = 10 * time.Minute
)

var (
	ErrPlaybackMediaMissing  = errors.New("playback media is not ready")
	ErrPlaybackMediaBusy     = errors.New("all temporary playback media slots are in use")
	ErrPlaybackMediaTooLarge = errors.New("temporary playback media exceeds the size limit")
)

type PlaybackMediaKey struct {
	SongID, Revision int64
	Client, Session  string
	Options          PlaybackMediaOptions
}

type PlaybackMedia struct {
	Path, ETag string
}

type PlaybackMediaOptions struct {
	Format              string
	Bitrate, TrackIndex int
	Normalize           bool
	Seek, Speed         float64
}

// BuildPlaybackMedia produces a seekable representation and removes intermediate input.
func (c *CacheService) BuildPlaybackMedia(ctx context.Context, song *models.Song, opts PlaybackMediaOptions) (string, error) {
	input, err := c.FetchUncachedSong(ctx, song, MaxPlaybackMediaBytes)
	if err != nil {
		return "", err
	}
	keepInput := false
	defer func() {
		if !keepInput {
			_ = os.Remove(input)
		}
	}()
	if opts.TrackIndex >= 0 {
		opts.Format = c.PlanTrackExtraction(ctx, input, opts.TrackIndex)
		opts.Bitrate = 0
	}
	if opts.Seek > 0 {
		if duration, _ := c.UncachedSongDuration(ctx, input); duration > 0 && opts.Seek >= duration-3 {
			opts.Seek = 0
		}
	}
	shifted := opts.Seek > 0 || speedActive(opts.Speed)
	if shifted {
		opts.Format = "mp3"
		if opts.Bitrate == 0 {
			opts.Bitrate = DefaultPipeBitrateKbps
		}
	}
	if shifted || opts.TrackIndex >= 0 || opts.Bitrate > 0 || opts.Normalize || NeedsTranscodeForServe(song, input, opts.Format) {
		path, err := c.transcodeUncached(ctx, input, song, opts.Format, opts.Bitrate, opts.TrackIndex, opts.Normalize,
			filePlaybackTransform{seek: opts.Seek, speed: opts.Speed, maxBytes: MaxPlaybackMediaBytes})
		switch {
		case err == nil:
			return path, nil
		case errors.Is(err, ErrPlaybackMediaTooLarge) || ctx.Err() != nil:
			return "", err
		default:
			slog.Warn("temporary playback transcode failed, serving original", "songId", song.ID, "error", err)
		}
	}
	keepInput = true
	return input, nil
}

// ProbePlaybackSource checks availability without starting a download or converter.
func (c *CacheService) ProbePlaybackSource(ctx context.Context, song *models.Song) (int, error) {
	resp, err := c.requestUncachedMedia(ctx, song, http.MethodHead, "")
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusMethodNotAllowed, http.StatusNotImplemented, http.StatusNotFound:
	default:
		return resp.StatusCode, nil
	}
	resp, err = c.requestUncachedMedia(ctx, song, http.MethodGet, "bytes=0-0")
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusPartialContent {
		return http.StatusOK, nil
	}
	return resp.StatusCode, nil
}

func (c *CacheService) ProbePlaybackDuration(ctx context.Context, song *models.Song) float64 {
	return c.sourceMetadataExtractor().ProbeDurationFromURL(ctx, song.URL)
}

type playbackMediaEntry struct {
	ready   chan struct{}
	cancel  context.CancelFunc // non-nil while building
	media   PlaybackMedia
	err     error
	readers int
	idle    time.Time
	timer   *time.Timer
}

// AcquirePlaybackMedia shares one representation between requests for a play.
// Passing a nil builder only checks for an already finished representation.
// Release the result after serving it so expiry cannot race an open file.
func (c *CacheService) AcquirePlaybackMedia(ctx context.Context, key PlaybackMediaKey, build func(context.Context) (string, error)) (PlaybackMedia, func(), error) {
	c.playbackMediaMu.Lock()
	entry := c.playbackMedia[key]
	// A previous request may have disconnected just before this one arrived.
	// Give its canceled builder time to release the slot before retrying.
	for build != nil && entry != nil && entry.readers == 0 && entry.cancel != nil {
		ready := entry.ready
		c.playbackMediaMu.Unlock()
		select {
		case <-ctx.Done():
			return PlaybackMedia{}, nil, ctx.Err()
		case <-c.shutdownCtx.Done():
			return PlaybackMedia{}, nil, c.shutdownCtx.Err()
		case <-ready:
		}
		c.playbackMediaMu.Lock()
		entry = c.playbackMedia[key]
	}
	if c.shutdownCtx.Err() != nil {
		c.playbackMediaMu.Unlock()
		return PlaybackMedia{}, nil, c.shutdownCtx.Err()
	}
	switch {
	case build == nil && (entry == nil || entry.cancel != nil || entry.err != nil):
		c.playbackMediaMu.Unlock()
		return PlaybackMedia{}, nil, ErrPlaybackMediaMissing
	case entry == nil:
		if len(c.playbackMedia) >= maxPlaybackMedia && !c.evictIdlePlaybackMedia() {
			c.playbackMediaMu.Unlock()
			return PlaybackMedia{}, nil, ErrPlaybackMediaBusy
		}
		buildCtx, cancel := context.WithTimeout(c.shutdownCtx, playbackMediaTimeout)
		entry = &playbackMediaEntry{ready: make(chan struct{}), cancel: cancel}
		c.playbackMedia[key] = entry
		go c.buildPlaybackMedia(buildCtx, key, entry, build)
	case entry.timer != nil:
		entry.timer.Stop()
		entry.timer = nil
	}
	entry.readers++
	c.playbackMediaMu.Unlock()

	release := func() { c.releasePlaybackMedia(key, entry) }
	select {
	case <-ctx.Done():
		release()
		return PlaybackMedia{}, nil, ctx.Err()
	case <-entry.ready:
		if entry.err != nil {
			release()
			return PlaybackMedia{}, nil, entry.err
		}
		return entry.media, release, nil
	}
}

func (c *CacheService) buildPlaybackMedia(ctx context.Context, key PlaybackMediaKey, entry *playbackMediaEntry, build func(context.Context) (string, error)) {
	path, err := build(ctx)
	if err == nil {
		err = ctx.Err()
	}

	c.playbackMediaMu.Lock()
	defer c.playbackMediaMu.Unlock()
	entry.cancel()
	entry.cancel = nil
	entry.media.Path = path
	entry.err = err
	if err == nil {
		entry.media.ETag = `"` + rand.Text() + `"`
	}
	close(entry.ready)
	if entry.readers == 0 {
		c.removePlaybackMedia(key, entry)
	}
}

func (c *CacheService) releasePlaybackMedia(key PlaybackMediaKey, entry *playbackMediaEntry) {
	c.playbackMediaMu.Lock()
	defer c.playbackMediaMu.Unlock()
	entry.readers--
	if entry.readers != 0 {
		return
	}
	if entry.cancel != nil {
		entry.cancel()
		return
	}
	if entry.err != nil || c.shutdownCtx.Err() != nil {
		c.removePlaybackMedia(key, entry)
		return
	}
	entry.idle = time.Now()
	var timer *time.Timer
	timer = time.AfterFunc(playbackMediaIdle, func() {
		c.playbackMediaMu.Lock()
		defer c.playbackMediaMu.Unlock()
		if entry.timer == timer {
			c.removePlaybackMedia(key, entry)
		}
	})
	entry.timer = timer
}

// Caller holds playbackMediaMu. Active responses and unfinished downloads occupy their slots.
func (c *CacheService) evictIdlePlaybackMedia() bool {
	var oldest *playbackMediaEntry
	var oldestKey PlaybackMediaKey
	for key, entry := range c.playbackMedia {
		if entry.timer != nil && (oldest == nil || entry.idle.Before(oldest.idle)) {
			oldestKey, oldest = key, entry
		}
	}
	if oldest == nil {
		return false
	}
	c.removePlaybackMedia(oldestKey, oldest)
	return true
}

func (c *CacheService) closePlaybackMedia() {
	c.playbackMediaMu.Lock()
	defer c.playbackMediaMu.Unlock()
	for key, entry := range c.playbackMedia {
		if entry.timer != nil {
			c.removePlaybackMedia(key, entry)
		}
	}
}

func (c *CacheService) removePlaybackMedia(key PlaybackMediaKey, entry *playbackMediaEntry) {
	if entry.timer != nil {
		entry.timer.Stop()
		entry.timer = nil
	}
	delete(c.playbackMedia, key)
	if entry.media.Path != "" {
		_ = os.Remove(entry.media.Path)
	}
}
