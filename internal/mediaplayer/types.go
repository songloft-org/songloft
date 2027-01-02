package mediaplayer

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"math"
	"net/url"
	"slices"
	"strings"
	"time"
)

var (
	ErrInvalid     = errors.New("invalid media player request")
	ErrUnavailable = errors.New("media player unavailable")
	ErrConflict    = errors.New("media player action rejected")
	ErrInteraction = errors.New("interaction required on the player")
	ErrNotFound    = errors.New("media player not found")
	ErrTooLarge    = errors.New("media player queue too large")
	ErrTimeout     = errors.New("media player timed out")
)

const (
	ProviderListPath   = "/_host/media-players/list"
	ProviderActionPath = "/_host/media-players/action"
	ProviderPlayPath   = "/_host/media-players/play"
	ProviderQueuePath  = "/_host/media-players/queue"
)

type Action struct {
	// RequestID is a host-only query parameter. Keep the wire format of
	// existing plugin and remote client commands unchanged.
	RequestID     string   `json:"-"`
	Action        string   `json:"action" enums:"play,pause,stop,next,previous,set_volume,seek,set_play_mode,play_at"`
	Volume        *float64 `json:"volume,omitempty"`
	Position      *float64 `json:"position,omitempty"`
	PlayMode      string   `json:"play_mode,omitempty" enums:"order,loop,single,random,singlePlay"`
	Index         *int     `json:"index,omitempty"`
	QueueRevision int64    `json:"queue_revision,omitempty"`
	SessionID     string   `json:"session_id,omitempty"`
}

func (a Action) Validate() error {
	if (a.RequestID != "" && !validRequestID(a.RequestID)) || len(a.SessionID) > 128 ||
		(a.Action != "set_volume" && a.Volume != nil) ||
		(a.Action != "seek" && a.Position != nil) ||
		(a.Action != "set_play_mode" && a.PlayMode != "") ||
		(a.Action != "play_at" && (a.Index != nil || a.QueueRevision != 0)) {
		return ErrInvalid
	}
	switch a.Action {
	case "play", "pause", "stop", "next", "previous":
		return nil
	case "seek":
		if a.Position != nil && validPosition(*a.Position) {
			return nil
		}
	case "set_play_mode":
		if validMode(a.PlayMode) {
			return nil
		}
	case "play_at":
		if a.Index != nil && *a.Index >= 0 && a.QueueRevision > 0 && a.SessionID != "" {
			return nil
		}
	case "set_volume":
		if a.Volume != nil && *a.Volume >= 0 && *a.Volume <= 1 {
			return nil
		}
	}
	return ErrInvalid
}

type Media struct {
	SongID   int64   `json:"song_id,omitempty"`
	IsLive   bool    `json:"is_live,omitempty"`
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Album    string  `json:"album"`
	CoverURL *string `json:"cover_url"`
}

type State struct {
	SupportedSources  []string      `json:"supported_sources,omitempty"`
	QueueMode         string        `json:"queue_mode,omitempty" enums:"provider"`
	SessionID         string        `json:"session_id,omitempty"`
	Queue             *QueueSummary `json:"queue,omitempty"`
	PlayMode          string        `json:"play_mode,omitempty" enums:"order,loop,single,random,singlePlay"`
	Available         bool          `json:"available"`
	PlaybackState     string        `json:"playback_state" enums:"idle,playing,paused,buffering"`
	Capabilities      []string      `json:"capabilities"`
	Media             *Media        `json:"media"`
	Position          *float64      `json:"position"`
	Duration          *float64      `json:"duration"`
	PositionUpdatedAt *time.Time    `json:"position_updated_at"`
	PlaybackRate      *float64      `json:"playback_rate"`
	Volume            *float64      `json:"volume"`
}

type Device struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type" enums:"speaker,group,client,renderer"`
	Platform string `json:"platform,omitempty"`
	State
}

type Snapshot struct {
	Devices []Device `json:"devices"`
}

func ID(namespace, key string) string {
	digest := sha256.Sum256([]byte(namespace + "\x00" + key))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func (s State) normalized() State {
	switch s.PlaybackState {
	case "playing", "paused", "buffering":
	default:
		s.PlaybackState = "idle"
	}
	s.Capabilities = slices.DeleteFunc(slices.Clone(s.Capabilities), func(action string) bool {
		switch action {
		case "seek":
			return s.Media != nil && s.Media.IsLive
		case "set_volume", "set_play_mode", "get_queue", "play_at":
			return false
		}
		return (Action{Action: action}).Validate() != nil
	})
	slices.Sort(s.Capabilities)
	s.Capabilities = slices.Compact(s.Capabilities)
	if s.Capabilities == nil {
		s.Capabilities = []string{}
	}
	s.SupportedSources = slices.DeleteFunc(slices.Clone(s.SupportedSources), func(source string) bool {
		return source != "song" && source != "playlist" && source != "queue" && source != "radio"
	})
	slices.Sort(s.SupportedSources)
	s.SupportedSources = slices.Compact(s.SupportedSources)
	if !validMode(s.PlayMode) {
		s.PlayMode = ""
	}
	if s.QueueMode != "provider" {
		s.QueueMode = ""
	}
	if len(s.SessionID) > 128 {
		s.SessionID = ""
	}
	if s.SessionID == "" || s.Queue == nil || !s.Queue.valid() {
		s.Queue = nil
		s.Capabilities = slices.DeleteFunc(s.Capabilities, func(a string) bool { return a == "get_queue" || a == "play_at" })
	}
	if s.Media != nil {
		media := s.Media.normalized()
		s.Media = &media
	}
	if s.Volume != nil && (*s.Volume < 0 || *s.Volume > 1) {
		s.Volume = nil
	}
	if s.Position != nil && *s.Position < 0 {
		s.Position = nil
	}
	if s.Duration != nil && *s.Duration <= 0 {
		s.Duration = nil
	}
	if s.PlaybackRate != nil && *s.PlaybackRate <= 0 {
		s.PlaybackRate = nil
	}
	if s.Position == nil {
		s.PositionUpdatedAt = nil
	}
	return s
}

func (media Media) normalized() Media {
	if !validID(media.SongID) {
		media.SongID = 0
	}
	if media.CoverURL != nil {
		cover, err := url.Parse(*media.CoverURL)
		local := err == nil && cover.Host == "" && cover.Scheme == "" && strings.HasPrefix(cover.Path, "/api/v1/songs/") && strings.HasSuffix(cover.Path, "/cover")
		external := err == nil && cover.User == nil && cover.Host != "" && (cover.Scheme == "http" || cover.Scheme == "https")
		if (!local && !external) || cover.Query().Has("access_token") || cover.Query().Has("token") {
			media.CoverURL = nil
		}
	}
	return media
}

func (s State) checkAction(action Action) error {
	if !s.Available {
		return ErrUnavailable
	}
	if !slices.Contains(s.Capabilities, action.Action) {
		return ErrConflict
	}
	if action.SessionID != "" && action.SessionID != s.SessionID {
		return ErrConflict
	}
	if action.Action == "play_at" && (s.Queue == nil || action.QueueRevision != s.Queue.Revision || *action.Index >= s.Queue.Total) {
		return ErrConflict
	}
	if action.Action == "seek" && ((s.Media != nil && s.Media.IsLive) || (s.Duration != nil && *action.Position >= *s.Duration)) {
		return ErrConflict
	}
	return nil
}

func positionAt(state State, now time.Time) float64 {
	position := *state.Position
	if state.PlaybackState == "playing" && state.PositionUpdatedAt != nil {
		rate := 1.0
		if state.PlaybackRate != nil {
			rate = *state.PlaybackRate
		}
		position += math.Max(0, now.Sub(*state.PositionUpdatedAt).Seconds()) * rate
	}
	if state.Duration != nil {
		position = math.Min(position, *state.Duration)
	}
	return position
}
