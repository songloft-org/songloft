package jsplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"songloft/internal/database"
	"songloft/internal/mediaplayer"
)

func (m *Manager) SetMediaPlayerChangeHandler(handler func()) {
	m.mediaPlayerMu.Lock()
	defer m.mediaPlayerMu.Unlock()
	m.onMediaPlayerChange = handler
}

func (m *Manager) mediaPlayerChanged() {
	m.mediaPlayerMu.RLock()
	handler := m.onMediaPlayerChange
	m.mediaPlayerMu.RUnlock()
	if handler != nil {
		handler()
	}
}

func (m *Manager) MediaPlayerProviders(ctx context.Context) []string {
	var providers []string
	m.mediaPlayerProviders.Range(func(key, _ any) bool {
		entry := key.(string)
		plugin, err := m.repo.GetByEntryPath(ctx, entry)
		if errors.Is(err, database.ErrNotFound) || (err == nil && plugin.Status == JSPluginStatusInactive) {
			m.mediaPlayerProviders.Delete(entry)
			return true
		}
		providers = append(providers, entry)
		return true
	})
	return providers
}

func (m *Manager) ListMediaPlayers(ctx context.Context, entry string) ([]mediaplayer.Device, error) {
	status, _, body, err := m.InvokeHTTP(ctx, entry, "GET", mediaplayer.ProviderListPath, nil, nil)
	if err != nil || status != http.StatusOK {
		return nil, fmt.Errorf("list media players: HTTP %d: %v", status, err)
	}
	var snapshot mediaplayer.Snapshot
	if err := json.Unmarshal(body, &snapshot); err != nil {
		return nil, fmt.Errorf("decode media players: %w", err)
	}
	if snapshot.Devices == nil {
		return nil, errors.New("missing media player devices array")
	}
	if version, _ := m.mediaPlayerProviders.Load(entry); version != 2 {
		for i := range snapshot.Devices {
			d := &snapshot.Devices[i]
			d.SupportedSources, d.Queue, d.QueueMode, d.PlayMode, d.SessionID = nil, nil, "", "", ""
			d.Capabilities = slices.DeleteFunc(d.Capabilities, func(a string) bool { return a != "set_volume" && (mediaplayer.Action{Action: a}).Validate() != nil })
		}
	}
	return snapshot.Devices, nil
}

func (m *Manager) ControlMediaPlayer(ctx context.Context, entry, id string, action mediaplayer.Action) error {
	return m.invokePlayer(ctx, entry, mediaplayer.ProviderActionPath, struct {
		ID string `json:"id"`
		mediaplayer.Action
	}{ID: id, Action: action}, nil)
}

func (m *Manager) PlayMedia(ctx context.Context, entry, id string, request mediaplayer.PlayRequest) (mediaplayer.PlayResult, error) {
	var result mediaplayer.PlayResult
	err := m.invokePlayer(ctx, entry, mediaplayer.ProviderPlayPath, struct {
		ID string `json:"id"`
		mediaplayer.PlayRequest
	}{id, request}, &result)
	return result, err
}

func (m *Manager) MediaQueue(ctx context.Context, entry, id string, query mediaplayer.QueueQuery) (mediaplayer.Queue, error) {
	var result mediaplayer.Queue
	err := m.invokePlayer(ctx, entry, mediaplayer.ProviderQueuePath, struct {
		ID string `json:"id"`
		mediaplayer.QueueQuery
	}{id, query}, &result)
	return result, err
}

func (m *Manager) invokePlayer(ctx context.Context, entry, path string, request, output any) error {
	version, registered := m.mediaPlayerProviders.Load(entry)
	if !registered {
		return mediaplayer.ErrNotFound
	}
	if path != mediaplayer.ProviderActionPath && version != 2 {
		return mediaplayer.ErrConflict
	}
	body, err := json.Marshal(request)
	if err != nil {
		return err
	}
	status, _, data, err := m.InvokeHTTP(ctx, entry, "POST", path, nil, body)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrCallTimeout) {
			return mediaplayer.ErrTimeout
		}
		return mediaplayer.ErrUnavailable
	}
	switch status {
	case http.StatusOK:
		if output == nil || json.Unmarshal(data, output) != nil {
			return mediaplayer.ErrUnavailable
		}
		return nil
	case http.StatusNoContent:
		if output != nil {
			return mediaplayer.ErrUnavailable
		}
		return nil
	case http.StatusBadRequest:
		return mediaplayer.ErrInvalid
	case http.StatusGatewayTimeout:
		return mediaplayer.ErrTimeout
	case http.StatusNotFound:
		return mediaplayer.ErrNotFound
	case http.StatusConflict:
		return mediaplayer.ErrConflict
	default:
		return mediaplayer.ErrUnavailable
	}
}
