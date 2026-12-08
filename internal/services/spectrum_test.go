package services

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestSpectrumService_PathExistsDelete(t *testing.T) {
	dir := t.TempDir()
	s := NewSpectrumService(dir)

	p := s.Path(42)
	want := filepath.Join(dir, "42.spc")
	if p != want {
		t.Errorf("path %q, want %q", p, want)
	}
	if s.Exists(42) {
		t.Error("should not exist initially")
	}

	// 写一个有效头部的假文件
	stub := make([]byte, spectrumHeaderSize+spectrumBands)
	copy(stub, spectrumMagic)
	if err := os.WriteFile(p, stub, 0o644); err != nil {
		t.Fatal(err)
	}
	if !s.Exists(42) {
		t.Error("should exist after write")
	}
	buf, err := s.Read(42)
	if err != nil || !bytes.Equal(buf, stub) {
		t.Errorf("read mismatch: %v", err)
	}

	if err := s.Delete(42); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if s.Exists(42) {
		t.Error("should not exist after delete")
	}
	// 重复删除不报错
	if err := s.Delete(42); err != nil {
		t.Errorf("delete missing should be no-op: %v", err)
	}
}

func TestSpectrumService_GenerateSkipsExisting(t *testing.T) {
	dir := t.TempDir()
	s := NewSpectrumService(dir)

	// 已存在有效文件时，force=false 应跳过且不碰源文件
	stub := make([]byte, spectrumHeaderSize+spectrumBands)
	copy(stub, spectrumMagic)
	if err := os.WriteFile(s.Path(7), stub, 0o644); err != nil {
		t.Fatal(err)
	}
	err := s.Generate(context.Background(), 7, "/nonexistent/source.mp3", 0, 0, false)
	if err != nil {
		t.Errorf("skip existing should not error, got %v", err)
	}
	buf, _ := os.ReadFile(s.Path(7))
	if !bytes.Equal(buf, stub) {
		t.Error("existing file was modified")
	}
}

func TestSpectrumService_GenerateMissingSource(t *testing.T) {
	dir := t.TempDir()
	s := NewSpectrumService(dir)
	err := s.Generate(context.Background(), 8, "/nonexistent/source.mp3", 0, 0, true)
	if err == nil {
		t.Error("expected error for missing source")
	}
}
