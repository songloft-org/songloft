package jsplugin

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
)

// hash 错误定义（开发期严格校验，不做任何「空容忍」降级）。
var (
	// ErrManifestHashMissing plugin.json 缺少 entryHash 或 zipHash 字段。
	ErrManifestHashMissing = errors.New("plugin.json: entryHash / zipHash is required")
	// ErrManifestHashInvalid hash 字段格式不是 64 位小写 hex。
	ErrManifestHashInvalid = errors.New("plugin.json: entryHash / zipHash must be 64-char lowercase hex")
	// ErrManifestHashMismatch hash 字段值与 zip 实际内容不一致。
	ErrManifestHashMismatch = errors.New("plugin.json: entryHash / zipHash does not match zip content")
)

// manifestHashRegexp 64 位小写 hex 字符串。
var manifestHashRegexp = regexp.MustCompile(`^[0-9a-f]{64}$`)

// sha256HexSum 计算字节数据的 SHA256 十六进制字符串（64 位小写 hex）。
// 与旧 loader.go 中的 sha256Hex 行为一致，保留用于非规范化场景。
func sha256HexSum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// ValidateHashField 校验 hash 字段是否为 64 位小写 hex；空 / 非法直接返回错误。
func ValidateHashField(field, value string) error {
	if value == "" {
		return fmt.Errorf("%w: %s is empty", ErrManifestHashMissing, field)
	}
	if !manifestHashRegexp.MatchString(value) {
		return fmt.Errorf("%w: %s=%q", ErrManifestHashInvalid, field, value)
	}
	return nil
}

// ComputeEntryHash 计算 zip 内指定入口文件的 sha256（64 位小写 hex）。
//
// 注意：mainPath 是 plugin.json 中的 main 字段（例如 "main.js"）。
func ComputeEntryHash(zipData []byte, mainPath string) (string, error) {
	reader, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return "", fmt.Errorf("open zip: %w", err)
	}
	for _, f := range reader.File {
		if f.Name != mainPath {
			continue
		}
		return hashZipEntry(f)
	}
	return "", fmt.Errorf("entry %q not found in zip", mainPath)
}

const (
	// maxPluginEntrySize 是插件压缩包内单个文件的解压上限。
	maxPluginEntrySize = 128 << 20 // 128 MiB
	// maxPluginTotalUncompressed 是单个插件包所有文件的解压总量上限。
	// 下载端只限制压缩后尺寸（100MB），不限制解压后尺寸，缺少这层保护可被 zip bomb 打爆内存。
	maxPluginTotalUncompressed = 512 << 20 // 512 MiB
)

// checkZipEntrySize 在读取条目前校验声明大小并累计总量。
func checkZipEntrySize(f *zip.File, total *uint64) error {
	if f.FileInfo().IsDir() {
		return nil
	}
	if f.UncompressedSize64 > maxPluginEntrySize {
		return fmt.Errorf("zip entry %q too large: %d bytes", f.Name, f.UncompressedSize64)
	}
	*total += f.UncompressedSize64
	if *total > maxPluginTotalUncompressed {
		return fmt.Errorf("zip total uncompressed size exceeds %d bytes", maxPluginTotalUncompressed)
	}
	return nil
}

func copyLimitedZipEntry(dst io.Writer, f *zip.File, limit int64) error {
	if f.UncompressedSize64 > uint64(limit) {
		return fmt.Errorf("zip entry %q exceeds size limit %d", f.Name, limit)
	}
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("open %q: %w", f.Name, err)
	}
	defer rc.Close()
	n, err := io.Copy(dst, io.LimitReader(rc, limit+1))
	if err != nil {
		return fmt.Errorf("read %q: %w", f.Name, err)
	}
	if n > limit {
		return fmt.Errorf("zip entry %q exceeds size limit %d", f.Name, limit)
	}
	return nil
}

func readLimitedZipEntry(f *zip.File, limit int64) ([]byte, error) {
	var data bytes.Buffer
	if err := copyLimitedZipEntry(&data, f, limit); err != nil {
		return nil, err
	}
	return data.Bytes(), nil
}

func hashZipEntry(f *zip.File) (string, error) {
	hasher := sha256.New()
	if err := copyLimitedZipEntry(hasher, f, maxPluginEntrySize); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// ComputeCanonicalZipHash 按规范化算法计算 zip 的 hash（64 位小写 hex）。
//
// 算法（与 @songloft/plugin-builder 保持一致）：
//  1. 枚举 zip 内所有**非 plugin.json**的普通文件（跳过目录与 plugin.json 本身）
//  2. 按文件名 Unicode 升序排序
//  3. 对每个文件写入：`<path>\n<sha256Hex(content)>\n`
//  4. 对最终拼接串再算 sha256，返回 64 位小写 hex
//
// 该算法对 zip 内文件顺序、元数据（modtime / 压缩方式）不敏感，
// 任意机器重打包结果一致；且排除 plugin.json 自身，避免 hash 写回
// plugin.json 引起的循环依赖。
func ComputeCanonicalZipHash(zipData []byte) (string, error) {
	reader, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return "", fmt.Errorf("open zip: %w", err)
	}

	type entry struct {
		path string
		hash string
	}
	entries := make([]entry, 0, len(reader.File))
	var total uint64

	for _, f := range reader.File {
		// 跳过目录条目。
		if f.FileInfo().IsDir() {
			continue
		}
		if err := checkZipEntrySize(f, &total); err != nil {
			return "", err
		}
		// 清单参与体积校验，其内容不参与规范化哈希。
		if f.Name == "plugin.json" {
			continue
		}
		hash, err := hashZipEntry(f)
		if err != nil {
			return "", err
		}
		entries = append(entries, entry{path: f.Name, hash: hash})
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].path < entries[j].path })

	hasher := sha256.New()
	for _, e := range entries {
		hasher.Write([]byte(e.path))
		hasher.Write([]byte{'\n'})
		hasher.Write([]byte(e.hash))
		hasher.Write([]byte{'\n'})
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}
