package jsplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"songloft/internal/database"
	"songloft/internal/mediaplayer"
)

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
	return snapshot.Devices, nil
}

func (m *Manager) ControlMediaPlayer(ctx context.Context, entry, id string, action mediaplayer.Action) error {
	if _, registered := m.mediaPlayerProviders.Load(entry); !registered {
		return mediaplayer.ErrNotFound
	}
	body, err := json.Marshal(struct {
		ID string `json:"id"`
		mediaplayer.Action
	}{ID: id, Action: action})
	if err != nil {
		return err
	}
	status, _, _, err := m.InvokeHTTP(ctx, entry, "POST", mediaplayer.ProviderActionPath, nil, body)
	if err != nil {
		return mediaplayer.ErrUnavailable
	}
	switch status {
	case http.StatusNoContent:
		return nil
	case http.StatusNotFound:
		return mediaplayer.ErrNotFound
	case http.StatusConflict:
		return mediaplayer.ErrConflict
	default:
		return mediaplayer.ErrUnavailable
	}
}
