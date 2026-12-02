package services

import (
	"encoding/json"
	"path"
	"strings"

	"songloft/internal/models"
)

var autoDownloadTargetFormats = map[string]struct{}{
	"mp3":  {},
	"m4a":  {},
	"ogg":  {},
	"flac": {},
	"wav":  {},
}

func normalizeAudioFormat(value string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(value)), ".")
}

func audioExtension(value string) string {
	if value == "" {
		return ""
	}
	if idx := strings.IndexAny(value, "?#"); idx >= 0 {
		value = value[:idx]
	}
	return normalizeAudioFormat(path.Ext(value))
}

func songSourceFormat(song *models.Song) string {
	if song == nil {
		return ""
	}
	if format := normalizeAudioFormat(song.Format); format != "" {
		return format
	}
	if format := audioExtension(song.URL); format != "" {
		return format
	}
	if song.SourceData == "" {
		return ""
	}
	var data struct {
		Path     string `json:"path"`
		URL      string `json:"url"`
		FilePath string `json:"file_path"`
	}
	if err := json.Unmarshal([]byte(song.SourceData), &data); err != nil {
		return ""
	}
	for _, candidate := range []string{data.Path, data.URL, data.FilePath} {
		if format := audioExtension(candidate); format != "" {
			return format
		}
	}
	return ""
}

func matchAutoDownloadRule(song *models.Song, rules []AutoDownloadRule) (string, string) {
	source := songSourceFormat(song)
	if source == "" {
		return "", ""
	}
	for _, rule := range rules {
		target := normalizeAudioFormat(rule.Target)
		if _, ok := autoDownloadTargetFormats[target]; !ok {
			continue
		}
		for _, candidate := range rule.Sources {
			if normalizeAudioFormat(candidate) == source {
				return target, strings.TrimSpace(rule.Quality)
			}
		}
	}
	return "", ""
}
