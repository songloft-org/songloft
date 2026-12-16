package fileutil

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// PublishSiblingExclusive exposes a completed staged file at an unused name in
// the same directory. A filesystem without hard links may support an exclusive
// rename. Copying into the final path could leave an incomplete file on exit.
func PublishSiblingExclusive(root *os.Root, stage, target string) error {
	dir := filepath.Dir(target)
	if filepath.Dir(stage) != dir || stage == target {
		return fs.ErrInvalid
	}
	parent, err := root.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	sourceName, targetName := filepath.Base(stage), filepath.Base(target)
	linkErr := parent.Link(sourceName, targetName)
	if linkErr == nil || errors.Is(linkErr, fs.ErrExist) {
		return linkErr
	}
	if err := renameSiblingExclusive(parent, sourceName, targetName); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return err
		}
		return fmt.Errorf("publish completed file without overwrite: %w", errors.Join(linkErr, err))
	}
	return nil
}
