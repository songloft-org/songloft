package fileutil

import (
	"errors"
	"os"
	"runtime"
	"testing"
)

func TestPublishSiblingExclusiveKeepsExistingTarget(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("stage.tmp", []byte("complete"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("occupied.mp3", []byte("existing"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := PublishSiblingExclusive(root, "stage.tmp", "occupied.mp3"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing destination: %v", err)
	}
	if data, err := root.ReadFile("occupied.mp3"); err != nil || string(data) != "existing" {
		t.Fatalf("existing destination changed: %q, %v", data, err)
	}
	if err := PublishSiblingExclusive(root, "stage.tmp", "new.mp3"); err != nil {
		t.Fatal(err)
	}
	if data, err := root.ReadFile("new.mp3"); err != nil || string(data) != "complete" {
		t.Fatalf("destination contents: %q, %v", data, err)
	}
}

func TestRenameSiblingExclusiveKeepsExistingTarget(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "android" && runtime.GOOS != "darwin" && runtime.GOOS != "ios" {
		t.Skip("native exclusive rename is unavailable on this platform")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("stage.tmp", []byte("complete"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("occupied.mp3", []byte("existing"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := renameSiblingExclusive(root, "stage.tmp", "occupied.mp3"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing destination: %v", err)
	}
	if err := renameSiblingExclusive(root, "stage.tmp", "new.mp3"); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Lstat("stage.tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged name still exists: %v", err)
	}
	if data, err := root.ReadFile("new.mp3"); err != nil || string(data) != "complete" {
		t.Fatalf("destination contents: %q, %v", data, err)
	}
}
