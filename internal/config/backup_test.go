package config

import "testing"

func TestPlaylistBackupMaxBytes(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int64
	}{
		{"128", 128 << 20},
		{"1", 1 << 20},
		{"0", 0},
		{"-1", 0},
		{"NaN", 0},
		{"8796093022207", 0},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("SONGLOFT_PLAYLIST_BACKUP_MAX_MIB", tc.value)
			got, err := PlaylistBackupMaxBytes()
			if got != tc.want || (err != nil) != (tc.want == 0) {
				t.Fatalf("max bytes %d, error %v, want %d", got, err, tc.want)
			}
		})
	}
}
