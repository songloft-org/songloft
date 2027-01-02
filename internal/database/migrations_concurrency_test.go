package database_test

import (
	"testing"

	"songloft/internal/database/testutil"
)

// Separate databases must be able to apply the embedded migrations concurrently.
// Run with -race to catch writes to process-wide goose settings during Open.
func TestConcurrentDatabaseMigrations(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := testutil.OpenMemoryDB(t)
			for _, id := range []int64{1, 2} {
				playlist, err := db.PlaylistRepository().GetByID(t.Context(), id)
				if err != nil {
					t.Fatalf("load built-in playlist %d: %v", id, err)
				}
				if playlist.ID != id {
					t.Fatalf("got playlist %d, want %d", playlist.ID, id)
				}
			}
		})
	}
}
