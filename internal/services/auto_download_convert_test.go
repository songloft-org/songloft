package services

import (
	"testing"

	"songloft/internal/models"
)

func TestSongSourceFormat(t *testing.T) {
	tests := []struct {
		name string
		song models.Song
		want string
	}{
		{"format field", models.Song{Format: "MOV"}, "mov"},
		{"url extension", models.Song{URL: "https://cdn.example.com/a/b.webm?token=1"}, "webm"},
		{"source_data path", models.Song{SourceData: `{"path":"videos/x.mov"}`}, "mov"},
		{"source_data url fallback", models.Song{SourceData: `{"url":"https://x/y.m4v"}`}, "m4v"},
		{"empty", models.Song{}, ""},
		{"invalid source_data", models.Song{SourceData: "not-json"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := songSourceFormat(&tc.song); got != tc.want {
				t.Fatalf("songSourceFormat() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMatchAutoDownloadRule(t *testing.T) {
	rules := []AutoDownloadRule{
		{Sources: []string{"flac"}, Target: "mp3", Quality: "320"},
		{Sources: []string{"mov", "mp4"}, Target: "m4a"},
		{Sources: []string{"aac"}, Target: "mp4"},
	}
	tests := []struct {
		name        string
		song        models.Song
		wantFormat  string
		wantQuality string
	}{
		{"hit with quality", models.Song{Format: "flac"}, "mp3", "320"},
		{"hit second source", models.Song{Format: "mp4"}, "m4a", ""},
		{"first match wins", models.Song{Format: "mov"}, "m4a", ""},
		{"no match", models.Song{Format: "wav"}, "", ""},
		{"invalid target ignored", models.Song{Format: "aac"}, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			format, quality := matchAutoDownloadRule(songSourceFormat(&tc.song), rules)
			if format != tc.wantFormat || quality != tc.wantQuality {
				t.Fatalf("matchAutoDownloadRule() = (%q, %q), want (%q, %q)", format, quality, tc.wantFormat, tc.wantQuality)
			}
		})
	}
}
