package jsplugin

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// sha256Hex 计算字节数据的 SHA256 十六进制字符串
func sha256Hex(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// readEntryFromZip 从 ZIP 字节中读取入口文件
// 优先级：baseName.jsc > baseName.js
// 返回：文件内容、实际文件名、错误
func readEntryFromZip(zipData []byte, mainField string) ([]byte, string, error) {
	reader, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return nil, "", fmt.Errorf("open zip: %w", err)
	}

	// 构造候选文件名列表（优先 .jsc）
	baseName := strings.TrimSuffix(mainField, filepath.Ext(mainField))
	candidates := []string{
		baseName + ".jsc",
		mainField, // 原始 .js 文件
	}

	for _, candidate := range candidates {
		for _, f := range reader.File {
			if f.Name == candidate {
				content, err := readLimitedZipEntry(f, maxPluginEntrySize)
				if err != nil {
					return nil, "", err
				}
				return content, candidate, nil
			}
		}
	}

	return nil, "", fmt.Errorf("entry file not found in zip (tried: %v)", candidates)
}

func extractStaticFromZip(zipData []byte, targetDir string) error {
	return extractPluginDir(zipData, targetDir, "static/", 0o666)
}

func extractBinFromZip(zipData []byte, targetDir string) error {
	return extractPluginDir(zipData, targetDir, "bin/", 0o755)
}

func extractPluginDir(zipData []byte, targetDir, prefix string, mode os.FileMode) error {
	reader, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return fmt.Errorf("open zip: %w", err)
	}

	var root *os.Root
	var total uint64
	for _, f := range reader.File {
		rel, ok := strings.CutPrefix(f.Name, prefix)
		rel = filepath.FromSlash(rel)
		if !ok || !filepath.IsLocal(rel) {
			continue
		}
		rel = filepath.Clean(rel)
		if err := checkZipEntrySize(f, &total); err != nil {
			return err
		}
		if root == nil {
			if err := os.MkdirAll(targetDir, 0o755); err != nil {
				return err
			}
			root, err = os.OpenRoot(targetDir)
			if err != nil {
				return err
			}
			defer root.Close()
		}
		if f.FileInfo().IsDir() {
			if err := root.MkdirAll(rel, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
			return err
		}
		file, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		copyErr := copyLimitedZipEntry(file, f, maxPluginEntrySize)
		closeErr := file.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

// loadBytecodeCache 尝试加载缓存的字节码
// 检查流程：
// 1. 读取 .sha256 文件获取记录的 source hash
// 2. 对比 source hash 与当前 entryHash（源码变了则缓存失效）
// 3. 读取 .jsc 文件
// 4. 计算 .jsc 的 SHA256 并验证完整性
// 返回 (字节码内容, 是否有效)
func loadBytecodeCache(jscPath, hashPath, currentEntryHash string) ([]byte, bool) {
	// 读取 hash 文件 — 格式为两行：第一行 source_hash，第二行 jsc_hash
	hashData, err := os.ReadFile(hashPath)
	if err != nil {
		return nil, false // 无缓存
	}

	lines := strings.Split(strings.TrimSpace(string(hashData)), "\n")
	if len(lines) != 2 {
		return nil, false
	}

	savedSourceHash := lines[0]
	savedJscHash := lines[1]

	// 源码 hash 变了 → 缓存失效
	if savedSourceHash != currentEntryHash {
		os.Remove(jscPath)
		os.Remove(hashPath)
		return nil, false
	}

	// 读取 .jsc 文件
	jscData, err := os.ReadFile(jscPath)
	if err != nil {
		return nil, false
	}

	// 校验 .jsc 文件完整性
	actualJscHash := sha256Hex(jscData)
	if actualJscHash != savedJscHash {
		// hash 不匹配 = 被篡改，删除缓存
		slog.Warn("bytecode cache tampered, removing", "path", jscPath)
		os.Remove(jscPath)
		os.Remove(hashPath)
		return nil, false
	}

	return jscData, true
}

// saveBytecodeCache 保存字节码缓存和 hash 文件
func saveBytecodeCache(jscPath, hashPath string, bytecode []byte, sourceEntryHash string) {
	dir := filepath.Dir(jscPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		slog.Warn("create cache dir failed", "error", err)
		return
	}

	// 写入 .jsc
	if err := os.WriteFile(jscPath, bytecode, 0o644); err != nil {
		slog.Warn("write bytecode cache failed", "error", err)
		return
	}

	// 计算 .jsc hash 并写入 hash 文件（两行：source_hash + jsc_hash）
	jscHash := sha256Hex(bytecode)
	hashContent := sourceEntryHash + "\n" + jscHash
	if err := os.WriteFile(hashPath, []byte(hashContent), 0o644); err != nil {
		slog.Warn("write hash file failed", "error", err)
		os.Remove(jscPath) // 清理不完整的缓存
		return
	}

	slog.Info("bytecode cached", "path", jscPath)
}

// readPluginManifestFromZip 从 ZIP 中读取并解析 plugin.json
func readPluginManifestFromZip(zipData []byte) (*PluginManifest, error) {
	reader, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return nil, fmt.Errorf("open zip: %w", err)
	}

	for _, f := range reader.File {
		if f.Name == "plugin.json" {
			const maxManifestSize = 1 << 20 // 清单文件不该超过 1 MiB
			data, err := readLimitedZipEntry(f, maxManifestSize)
			if err != nil {
				return nil, err
			}

			var manifest PluginManifest
			if err := json.Unmarshal(data, &manifest); err != nil {
				return nil, fmt.Errorf("parse plugin.json: %w", err)
			}

			return &manifest, nil
		}
	}

	return nil, fmt.Errorf("plugin.json not found in zip")
}
