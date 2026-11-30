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
)

const (
	ProviderListPath   = "/_host/media-players/list"
	ProviderActionPath = "/_host/media-players/action"
)

type Action struct {
	Action string   `json:"action" enums:"play,pause,stop,next,previous,set_volume"`
	Volume *float64 `json:"volume,omitempty"`
}

func (a Action) Validate() error {
	switch a.Action {
	case "play", "pause", "stop", "next", "previous":
		if a.Volume == nil {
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
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Album    string  `json:"album"`
	CoverURL *string `json:"cover_url"`
}

type State struct {
	Available         bool       `json:"available"`
	PlaybackState     string     `json:"playback_state" enums:"idle,playing,paused,buffering"`
	Capabilities      []string   `json:"capabilities"`
	Media             *Media     `json:"media"`
	Position          *float64   `json:"position"`
	Duration          *float64   `json:"duration"`
	PositionUpdatedAt *time.Time `json:"position_updated_at"`
	PlaybackRate      *float64   `json:"playback_rate"`
	Volume            *float64   `json:"volume"`
}

type Device struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type" enums:"speaker,group,client"`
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
		if action == "set_volume" {
			return false
		}
		return (Action{Action: action}).Validate() != nil
	})
	slices.Sort(s.Capabilities)
	s.Capabilities = slices.Compact(s.Capabilities)
	if s.Capabilities == nil {
		s.Capabilities = []string{}
	}
	if s.Media != nil {
		media := *s.Media
		if media.CoverURL != nil {
			cover, err := url.Parse(*media.CoverURL)
			local := err == nil && cover.Host == "" && cover.Scheme == "" && strings.HasPrefix(cover.Path, "/api/v1/songs/") && strings.HasSuffix(cover.Path, "/cover")
			external := err == nil && cover.User == nil && cover.Host != "" && (cover.Scheme == "http" || cover.Scheme == "https")
			if (!local && !external) || cover.Query().Has("access_token") || cover.Query().Has("token") {
				media.CoverURL = nil
			}
		}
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

func (s State) checkAction(action Action) error {
	if !s.Available {
		return ErrUnavailable
	}
	if !slices.Contains(s.Capabilities, action.Action) {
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
