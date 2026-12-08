package services

import (
	"math"
	"testing"
)

func TestFFT_SinePeak(t *testing.T) {
	// 8kHz 采样下 1000Hz 正弦，FFT 后应在 bin≈128 处出现明显峰值。
	const n = 1024
	re := make([]float64, n)
	im := make([]float64, n)
	for i := 0; i < n; i++ {
		re[i] = math.Sin(2 * math.Pi * 1000 * float64(i) / 8000)
	}
	fft(re, im, n)

	maxIdx, maxMag := 0, 0.0
	for k := 0; k < n/2; k++ {
		mag := math.Hypot(re[k], im[k])
		if mag > maxMag {
			maxMag, maxIdx = mag, k
		}
	}
	if maxIdx < 126 || maxIdx > 130 {
		t.Errorf("sine peak at bin %d, want ~128 (1000Hz @8kHz/1024)", maxIdx)
	}
	if maxMag < 100 {
		t.Errorf("sine peak magnitude %.1f too small", maxMag)
	}
}

func TestBandEdges_MonotonicAndInRange(t *testing.T) {
	edges := bandEdges(spectrumBands, spectrumFFTSize, spectrumSampleRate)
	if len(edges) != spectrumBands+1 {
		t.Fatalf("edges len %d, want %d", len(edges), spectrumBands+1)
	}
	for i := 1; i < len(edges); i++ {
		if edges[i] <= edges[i-1] {
			t.Errorf("edges not increasing at %d: %d <= %d", i, edges[i], edges[i-1])
		}
		if edges[i] >= spectrumFFTSize/2 {
			t.Errorf("edge %d out of range: %d", i, edges[i])
		}
	}
}

func TestSpectrumCodec_RoundTrip(t *testing.T) {
	s := &spectrumData{
		sampleRate: spectrumSampleRate,
		frameMs:    spectrumFrameMs,
		bands:      spectrumBands,
		frames:     make([]spectrumFrame, 100),
	}
	for i := range s.frames {
		f := make(spectrumFrame, spectrumBands)
		for b := range f {
			f[b] = byte((i*b + b) % 256)
		}
		s.frames[i] = f
	}
	buf := s.encode()
	got, err := decodeSpectrum(buf)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.sampleRate != s.sampleRate || got.frameMs != s.frameMs || got.bands != s.bands {
		t.Errorf("header mismatch: %+v", got)
	}
	if len(got.frames) != len(s.frames) {
		t.Fatalf("frames %d, want %d", len(got.frames), len(s.frames))
	}
	for i := range s.frames {
		for b := range s.frames[i] {
			if got.frames[i][b] != s.frames[i][b] {
				t.Fatalf("frame %d band %d: got %d want %d", i, b, got.frames[i][b], s.frames[i][b])
			}
		}
	}
	// 解码后修改不应影响原 buffer（独立拷贝）
	got.frames[0][0] = 99
	if decodeCheck := buf[spectrumHeaderSize]; decodeCheck == 99 {
		t.Error("decode shares buffer with encoded bytes")
	}
}

func TestDecodeSpectrum_BadInput(t *testing.T) {
	cases := []struct {
		name string
		buf  []byte
		err  error
	}{
		{"too short", []byte("SPC1"), errSpectrumTruncated},
		{"bad magic", []byte("XXXX\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"), errSpectrumMagic},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := decodeSpectrum(c.buf)
			if err != c.err {
				t.Errorf("got %v, want %v", err, c.err)
			}
		})
	}
	// 声明帧数超过实际长度
	buf := []byte("SPC1")
	buf = append(buf, 0x40, 0x1f, 0x28, 0x00, 0x20, 0x00) // 8000, 40, 32
	buf = append(buf, 0xff, 0xff, 0xff, 0xff)             // 巨大帧数
	if _, err := decodeSpectrum(buf); err != errSpectrumTruncated {
		t.Errorf("huge frame count: got %v, want truncated", err)
	}
}

func TestAnalyzePCM_ProducesNormalizedFrames(t *testing.T) {
	// 造 1 秒 8kHz 正弦 PCM（1000Hz），应有约 25 帧。
	const sampleRate = 8000
	const seconds = 1
	pcm := make([]byte, sampleRate*seconds*2)
	for i := 0; i < sampleRate*seconds; i++ {
		v := int16(20000 * math.Sin(2*math.Pi*1000*float64(i)/sampleRate))
		pcm[i*2] = byte(v)
		pcm[i*2+1] = byte(v >> 8)
	}
	s := analyzePCM(pcm)
	if len(s.frames) == 0 {
		t.Fatal("no frames produced")
	}
	if len(s.frames) < 20 || len(s.frames) > 26 {
		t.Errorf("frame count %d, want ~25", len(s.frames))
	}
	// 至少一帧应接近满值（归一化后）
	max := 0
	for _, f := range s.frames {
		for _, v := range f {
			if int(v) > max {
				max = int(v)
			}
		}
	}
	if max < 200 {
		t.Errorf("max energy %d, want near 255", max)
	}
	// 编解码往返
	buf := s.encode()
	got, err := decodeSpectrum(buf)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.frames) != len(s.frames) {
		t.Errorf("roundtrip frames %d vs %d", len(got.frames), len(s.frames))
	}
}

func TestFrameAt(t *testing.T) {
	s := &spectrumData{frameMs: 40, frames: make([]spectrumFrame, 3)}
	for i, v := range []byte{10, 20, 30} {
		f := make(spectrumFrame, spectrumBands)
		for j := range f {
			f[j] = v
		}
		s.frames[i] = f
	}
	if s.frameAt(0)[0] != 10 {
		t.Error("frameAt(0) wrong")
	}
	if s.frameAt(50)[0] != 20 {
		t.Error("frameAt(50) wrong")
	}
	if s.frameAt(99999)[0] != 30 {
		t.Error("frameAt beyond end should clamp to last")
	}
	if s.frameAt(-5)[0] != 10 {
		t.Error("frameAt negative should clamp to first")
	}
}
