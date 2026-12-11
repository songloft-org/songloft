package services

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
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

func TestSpectrumService_Prune(t *testing.T) {
	dir := t.TempDir()
	s := NewSpectrumService(dir)
	stub := make([]byte, spectrumHeaderSize+spectrumBands)
	copy(stub, spectrumMagic)
	for _, id := range []int64{1, 2, 3} {
		if err := os.WriteFile(s.Path(id), stub, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 残留 .tmp 与无关文件
	if err := os.WriteFile(s.Path(4)+".tmp", stub, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	removed, err := s.Prune(map[int64]bool{1: true, 3: true})
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if removed != 2 { // id 2 的 .spc + id 4 的 .tmp
		t.Errorf("removed %d, want 2", removed)
	}
	if !s.Exists(1) || !s.Exists(3) || s.Exists(2) {
		t.Error("valid spectra should survive, orphan should go")
	}
	if _, err := os.Stat(filepath.Join(dir, "notes.txt")); err != nil {
		t.Error("unrelated file should not be touched")
	}
	// 再跑一次应幂等
	if n, err := s.Prune(map[int64]bool{1: true, 3: true}); err != nil || n != 0 {
		t.Errorf("second prune removed %d, err %v", n, err)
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

// 回归：两个并发请求生成同一首歌，后到的必须等先到的写完，
// 而不是直接 return nil 让调用方读到还没生成好的文件。
func TestSpectrumService_ConcurrentGenerateWaits(t *testing.T) {
	dir := t.TempDir()
	bin := t.TempDir()
	ffmpeg := filepath.Join(bin, "ffmpeg.cmd")
	src := filepath.Join(bin, "src.mp3")
	if err := os.WriteFile(src, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	// 假 ffmpeg：先等待再输出 2048 字节静音 PCM，制造并发窗口。
	script := "@echo off\r\nping -n 3 127.0.0.1 >nul\r\npython -c \"import sys;sys.stdout.buffer.write(bytes(2048))\"\r\n"
	if err := os.WriteFile(ffmpeg, []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	SetFingerprintFFmpegPath(ffmpeg)
	t.Cleanup(func() { SetFingerprintFFmpegPath("") })

	s := NewSpectrumService(dir)
	const songID = int64(777001)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = s.Generate(context.Background(), songID, src, 0, 0, false)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("request %d: %v", i, err)
		}
	}
	// 两个请求返回后文件必须已就绪（这是原 bug 的直接症状）。
	buf, err := s.Read(songID)
	if err != nil || len(buf) <= spectrumHeaderSize {
		t.Errorf("spectrum not ready after concurrent generate: len=%d err=%v", len(buf), err)
	}
}
