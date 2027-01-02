package mediaplayer

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"songloft/internal/database"
	"songloft/internal/models"
)

const (
	MaxQueueIDs  = 2000
	MaxQueuePage = 100
)

type Source struct {
	Type       string  `json:"type" enums:"song,radio,playlist,queue"`
	SongID     int64   `json:"song_id,omitempty"`
	PlaylistID int64   `json:"playlist_id,omitempty"`
	SongIDs    []int64 `json:"song_ids,omitempty"`
	StartIndex *int    `json:"start_index,omitempty"`
}

type PlayRequest struct {
	RequestID         string   `json:"request_id"`
	ExpectedSessionID *string  `json:"expected_session_id,omitempty"`
	Source            Source   `json:"source"`
	Position          *float64 `json:"position,omitempty"`
	PlayMode          string   `json:"play_mode,omitempty" enums:"order,loop,single,random,singlePlay"`
}

type PlayResult struct {
	SessionID     string `json:"session_id"`
	PlaybackState string `json:"playback_state" enums:"playing,buffering"`
}

type QueueSummary struct {
	Revision     int64 `json:"revision"`
	CurrentIndex int   `json:"current_index"`
	Total        int   `json:"total"`
	PlaylistID   int64 `json:"playlist_id,omitempty"`
}

type QueueQuery struct {
	Offset        int    `json:"offset"`
	Limit         int    `json:"limit"`
	SessionID     string `json:"session_id,omitempty"`
	QueueRevision int64  `json:"queue_revision,omitempty"`
}

type QueueItem struct {
	Media
	Index    int     `json:"index"`
	Duration float64 `json:"duration,omitempty"`
}

type Queue struct {
	QueueSummary
	SessionID string      `json:"session_id"`
	Items     []QueueItem `json:"items"`
}

// Legacy providers only implement discovery and transport controls.
type PlaybackProvider interface {
	PlayMedia(context.Context, string, string, PlayRequest) (PlayResult, error)
}
type QueueProvider interface {
	MediaQueue(context.Context, string, string, QueueQuery) (Queue, error)
}

func validMode(mode string) bool {
	switch mode {
	case "order", "loop", "single", "random", "singlePlay":
		return true
	}
	return false
}

func validRequestID(id string) bool      { return len(id) <= 128 && strings.TrimSpace(id) != "" }
func validID(id int64) bool              { return id > 0 && id <= 1<<53-1 }
func validPosition(seconds float64) bool { return seconds >= 0 && seconds <= math.MaxInt32 }

func (q QueueSummary) valid() bool {
	return validID(q.Revision) && q.Total > 0 && q.Total <= math.MaxInt32 && q.CurrentIndex >= 0 && q.CurrentIndex < q.Total && (q.PlaylistID == 0 || validID(q.PlaylistID))
}

func (r PlayRequest) Validate() error {
	if !validRequestID(r.RequestID) || (r.ExpectedSessionID != nil && len(*r.ExpectedSessionID) > 128) ||
		(r.PlayMode != "" && !validMode(r.PlayMode)) || (r.Position != nil && !validPosition(*r.Position)) {
		return ErrInvalid
	}
	src := r.Source
	if src.Type != "queue" && (src.SongIDs != nil || src.StartIndex != nil) {
		return ErrInvalid
	}
	switch src.Type {
	case "song", "radio":
		if !validID(src.SongID) || src.PlaylistID != 0 || (src.Type == "radio" && r.Position != nil && *r.Position != 0) {
			return ErrInvalid
		}
	case "playlist":
		if !validID(src.PlaylistID) || (src.SongID != 0 && !validID(src.SongID)) {
			return ErrInvalid
		}
	case "queue":
		if len(src.SongIDs) > MaxQueueIDs {
			return ErrTooLarge
		}
		if src.SongID != 0 || src.PlaylistID != 0 || src.StartIndex == nil || *src.StartIndex < 0 || *src.StartIndex >= len(src.SongIDs) {
			return ErrInvalid
		}
		for _, id := range src.SongIDs {
			if !validID(id) {
				return ErrInvalid
			}
		}
	default:
		return ErrInvalid
	}
	return nil
}

// Check library references before the provider has a chance to replace its queue.
// The provider must still recheck the target and session after loading its content.
func (s *Service) checkSource(ctx context.Context, req PlayRequest, supported []string) error {
	src := req.Source
	if !slices.Contains(supported, src.Type) {
		return ErrConflict
	}
	if src.Type == "playlist" {
		playlist, err := s.db.PlaylistRepository().GetByID(ctx, src.PlaylistID)
		if errors.Is(err, database.ErrNotFound) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if playlist.SongCount == 0 || (playlist.Type == models.PlaylistTypeRadio && (!slices.Contains(supported, "radio") || (req.Position != nil && *req.Position > 0))) {
			return ErrConflict
		}
		if src.SongID != 0 {
			inPlaylist, err := s.db.PlaylistSongRepository().ContainsSong(ctx, src.PlaylistID, src.SongID)
			if err != nil {
				return err
			}
			if !inPlaylist {
				return ErrConflict
			}
		}
		return nil
	}
	ids := src.SongIDs
	if src.Type != "queue" {
		ids = []int64{src.SongID}
	}
	types, err := s.db.SongRepository().ListTypesByIDs(ctx, ids)
	if err != nil {
		return err
	}
	for i, id := range ids {
		kind, ok := types[id]
		if !ok {
			return ErrNotFound
		}
		if src.Type != "queue" && (src.Type == "radio") != (kind == models.TypeRadio) {
			return ErrConflict
		}
		if kind == models.TypeRadio && (!slices.Contains(supported, "radio") || (src.StartIndex != nil && *src.StartIndex == i && req.Position != nil && *req.Position > 0)) {
			return ErrConflict
		}
	}
	return nil
}

// Keep a bounded receipt, not the (potentially large) original queue. A retry of
// an in-flight command waits for its result. Different commands may not overlap.
type receipt struct {
	fingerprint string
	done        chan struct{}
	expires     time.Time
	result      PlayResult
	err         error
}

func (s *Service) Play(ctx context.Context, id string, req PlayRequest) (PlayResult, error) {
	if err := req.Validate(); err != nil {
		return PlayResult{}, err
	}
	provider, ok := s.providers.(PlaybackProvider)
	if !ok {
		return PlayResult{}, ErrConflict
	}
	return s.mutate(ctx, id, "play", req.RequestID, req, func() (PlayResult, error) {
		return s.dispatchPlay(ctx, provider, id, req)
	})
}

// Both endpoints serialize mutations per device. Check for a matching receipt
// before reading device state: the first request may already have changed it.
// Legacy actions without a request ID still run once per HTTP request.
func (s *Service) mutate(ctx context.Context, id, operation, requestID string, payload any, dispatch func() (PlayResult, error)) (result PlayResult, err error) {
	var key, fingerprint string
	if requestID != "" {
		data, err := json.Marshal(payload)
		if err != nil {
			return PlayResult{}, ErrInvalid
		}
		key = ID(operation+":"+id, requestID)
		fingerprint = ID(operation, string(data))
	}
	s.mu.Lock()
	if key != "" {
		now := time.Now()
		for k, old := range s.receipts {
			if !old.expires.IsZero() && now.After(old.expires) {
				delete(s.receipts, k)
			}
		}
		if previous := s.receipts[key]; previous != nil {
			s.mu.Unlock()
			if previous.fingerprint != fingerprint {
				return PlayResult{}, ErrConflict
			}
			select {
			case <-ctx.Done():
				return PlayResult{}, ctx.Err()
			case <-previous.done:
				return previous.result, previous.err
			}
		}
	}
	if s.busy[id] {
		s.mu.Unlock()
		return PlayResult{}, ErrConflict
	}
	var entry *receipt
	if key != "" {
		// Keep room for frequent volume and transport changes as well as plays.
		if len(s.receipts) >= 4096 {
			s.mu.Unlock()
			return PlayResult{}, ErrUnavailable
		}
		entry = &receipt{fingerprint: fingerprint, done: make(chan struct{})}
		s.receipts[key] = entry
	}
	s.busy[id] = true
	s.mu.Unlock()

	// A provider panic still reaches the HTTP recovery middleware. Release
	// the device and give waiters an uncertain receipt in that case.
	err = ErrUnavailable
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.busy, id)
		if entry == nil {
			return
		}
		entry.result, entry.err = result, err
		if err != nil && !errors.Is(err, ErrTimeout) && !errors.Is(err, ErrUnavailable) {
			delete(s.receipts, key)
		} else {
			entry.expires = time.Now().Add(2 * time.Minute)
		}
		close(entry.done)
	}()
	return dispatch()
}

func (s *Service) dispatchPlay(ctx context.Context, provider PlaybackProvider, id string, req PlayRequest) (PlayResult, error) {
	t, err := s.pluginTarget(ctx, id)
	if err != nil {
		return PlayResult{}, err
	}
	if req.ExpectedSessionID != nil && (*req.ExpectedSessionID != t.device.SessionID || (*req.ExpectedSessionID == "" && t.device.PlaybackState != "idle")) {
		return PlayResult{}, ErrConflict
	}
	if err := s.checkSource(ctx, req, t.device.SupportedSources); err != nil {
		return PlayResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return PlayResult{}, err
	}
	// Once dispatched, a device may have started playback even when the HTTP
	// connection is lost. Finish this bounded call and retain the actual receipt
	// for a retry with the same request_id.
	actionCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	result, err := provider.PlayMedia(actionCtx, t.provider, t.localID, req)
	s.Invalidate()
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			err = ErrTimeout
		}
		return PlayResult{}, err
	}
	if result.SessionID == "" || len(result.SessionID) > 128 || (result.PlaybackState != "playing" && result.PlaybackState != "buffering") {
		return PlayResult{}, ErrUnavailable
	}
	return result, nil
}

func (s *Service) Queue(ctx context.Context, id string, q QueueQuery) (Queue, error) {
	if q.Offset < 0 || q.Limit < 1 || q.Limit > MaxQueuePage || q.QueueRevision < 0 || len(q.SessionID) > 128 {
		return Queue{}, ErrInvalid
	}
	provider, ok := s.providers.(QueueProvider)
	if !ok {
		return Queue{}, ErrConflict
	}
	t, err := s.pluginTarget(ctx, id)
	if err != nil {
		return Queue{}, err
	}
	d := t.device
	if d.Queue == nil || !slices.Contains(d.Capabilities, "get_queue") ||
		(q.SessionID != "" && d.SessionID != q.SessionID) || (q.QueueRevision != 0 && q.QueueRevision != d.Queue.Revision) {
		return Queue{}, ErrConflict
	}
	q.SessionID = d.SessionID
	q.QueueRevision = d.Queue.Revision
	queryCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	page, err := provider.MediaQueue(queryCtx, t.provider, t.localID, q)
	if err != nil {
		return Queue{}, err
	}
	if page.SessionID != q.SessionID || page.Revision != q.QueueRevision {
		return Queue{}, ErrConflict
	}
	if !page.valid() || page.Total != d.Queue.Total || page.Items == nil || len(page.Items) != min(q.Limit, max(0, page.Total-q.Offset)) {
		return Queue{}, ErrUnavailable
	}
	for i := range page.Items {
		item := &page.Items[i]
		if item.Index != q.Offset+i || item.Duration < 0 {
			return Queue{}, ErrUnavailable
		}
		item.Media = item.Media.normalized()
	}
	return page, nil
}
