package jsplugin

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"songloft/internal/database"
	"songloft/internal/database/testutil"
)

func TestPluginPackageDatabaseFailureRestoresFiles(t *testing.T) {
	db := testutil.OpenMemoryDB(t)
	dir := t.TempDir()
	archives, data := filepath.Join(dir, "archives"), filepath.Join(dir, "data")
	repo := db.JSPluginRepository()
	pm := NewPackageManager(archives, data, repo)
	first := createTestPluginZipWithStatic(t, testManifest("demo"), simpleJSCode, map[string]string{"index.html": "first"})
	upgraded := testManifest("demo")
	upgraded.Version = "2.0.0"
	second := createTestPluginZipWithStatic(t, upgraded, simpleJSCode, map[string]string{"index.html": "second"})
	const failedInstall = "CREATE TEMP TRIGGER fail_write BEFORE INSERT ON js_plugins BEGIN SELECT RAISE(ABORT, 'write failure'); END"
	const failedUpdate = "CREATE TEMP TRIGGER fail_write BEFORE UPDATE ON js_plugins BEGIN SELECT RAISE(ABORT, 'write failure'); END"
	exec := func(statement string) {
		t.Helper()
		if _, err := db.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(archives, "demo.jsplugin.zip")
	static := filepath.Join(data, "demo", "static", "index.html")
	assertArtifact := func(path string, expected []byte) {
		t.Helper()
		content, err := os.ReadFile(path)
		if expected == nil {
			if !os.IsNotExist(err) {
				t.Fatalf("%s should be absent: %v", path, err)
			}
		} else if err != nil || !bytes.Equal(content, expected) {
			t.Fatalf("%s did not match expected contents: %v", path, err)
		}
	}

	exec(failedInstall)
	if _, _, err := pm.InstallFromUpload(first); err == nil {
		t.Fatal("insert unexpectedly succeeded")
	}
	assertArtifact(archive, nil)
	assertArtifact(static, nil)
	if _, err := repo.GetByEntryPath(context.Background(), "demo"); !errors.Is(err, database.ErrNotFound) {
		t.Fatalf("expected no DB entry: %v", err)
	}

	exec("DROP TRIGGER fail_write")
	plugin, _, err := pm.InstallFromUpload(first)
	if err != nil {
		t.Fatal(err)
	}
	exec(failedUpdate)
	if _, _, err := pm.InstallFromUpload(second); err == nil {
		t.Fatal("update unexpectedly succeeded")
	}
	assertArtifact(archive, first)
	assertArtifact(static, []byte("first"))
	stored, err := repo.GetByID(context.Background(), plugin.ID)
	if err != nil || stored.Version != "1.0.0" {
		t.Fatalf("unexpected DB version after rollback: %+v, %v", stored, err)
	}
	for _, parent := range []string{archives, filepath.Join(data, "demo")} {
		leftovers, err := filepath.Glob(filepath.Join(parent, ".package-*"))
		if err != nil || len(leftovers) != 0 {
			t.Fatalf("temporary package files: %v, %v", leftovers, err)
		}
	}
}
