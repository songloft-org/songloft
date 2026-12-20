package jsplugin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"songloft/internal/fileutil"
)

func (pm *PackageManager) commitPluginPackage(ctx context.Context, plugin *JSPlugin, zipData []byte, save func(context.Context, *JSPlugin) error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}

	committed := false
	archive, err := stagePluginPath(filepath.Join(pm.pluginsDir, plugin.FilePath))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, archive.finish(committed)) }()

	static, err := stagePluginPath(filepath.Join(pm.dataDir, plugin.EntryPath, "static"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, static.finish(committed)) }()

	if err := os.WriteFile(archive.next, zipData, 0o644); err != nil {
		return fmt.Errorf("stage plugin ZIP: %w", err)
	}
	info, err := os.Stat(archive.next)
	if err != nil {
		return fmt.Errorf("stat staged plugin ZIP: %w", err)
	}
	plugin.FileModTime = info.ModTime().Format(time.RFC3339)
	if err := extractStaticFromZip(zipData, static.next); err != nil {
		return fmt.Errorf("stage plugin static files: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if err := archive.publishArchive(); err != nil {
		return err
	}
	if err := static.publish(); err != nil {
		return err
	}
	if err := save(ctx, plugin); err != nil {
		return fmt.Errorf("save plugin record: %w", err)
	}
	committed = true
	return nil
}

// Keep each replacement and its backup on the same filesystem as its target.
type stagedPluginPath struct {
	target    string
	dir       string
	next      string
	backup    string
	saved     bool
	published bool
	archive   bool
}

func stagePluginPath(target string) (*stagedPluginPath, error) {
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, fmt.Errorf("create plugin artifact directory: %w", err)
	}
	dir, err := os.MkdirTemp(parent, ".package-*")
	if err != nil {
		return nil, fmt.Errorf("create plugin staging directory: %w", err)
	}
	return &stagedPluginPath{
		target: target, dir: dir, next: filepath.Join(dir, "next"), backup: filepath.Join(dir, "previous"),
	}, nil
}

func (p *stagedPluginPath) publishArchive() error {
	p.archive = true
	if err := fileutil.LinkOrCopyExclusive(p.target, p.backup); err == nil {
		p.saved = true
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("back up %s: %w", p.target, err)
	}
	// Replacing the archive in place avoids a missing ZIP between renames.
	return p.publishNext()
}

func (p *stagedPluginPath) publish() error {
	if err := os.Rename(p.target, p.backup); err == nil {
		p.saved = true
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("back up %s: %w", p.target, err)
	}
	// A package without static assets has no staged static directory.
	if _, err := os.Lstat(p.next); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	return p.publishNext()
}

func (p *stagedPluginPath) publishNext() error {
	if err := os.Rename(p.next, p.target); err != nil {
		return fmt.Errorf("publish %s: %w", p.target, err)
	}
	p.published = true
	return nil
}

func (p *stagedPluginPath) finish(committed bool) error {
	if !committed {
		if p.published && !(p.archive && p.saved) {
			if err := os.RemoveAll(p.target); err != nil {
				return fmt.Errorf("remove uncommitted %s: %w", p.target, err)
			}
		}
		if p.saved && (!p.archive || p.published) {
			if err := os.Rename(p.backup, p.target); err != nil {
				return fmt.Errorf("restore %s from %s: %w", p.target, p.backup, err)
			}
		}
	}
	if err := os.RemoveAll(p.dir); err != nil {
		slog.Warn("remove plugin staging directory", "path", p.dir, "error", err)
	}
	return nil
}
