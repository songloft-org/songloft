// Package services: 频谱数据的核心算法与编解码。
//
// 设计目标：服务端一次性把音频分析成紧凑的频谱序列，客户端按播放进度回放。
// 这样各端（含用 libmpv 拿不到实时 PCM 的 Flutter）看到的频谱完全一致。
//
// 文件格式 SPC1（小端）：
//
//	"SPC1" | sampleRate u16 | frameMs u16 | bands u16 | frameCount u32 | frames...
//
//	每帧 bands 字节，每字节是该频段的能量 0-255。
//	4 分钟歌 @ 25fps / 32 频段 ≈ 192KB，全库可控。
package services

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
)

const (
	spectrumMagic      = "SPC1"
	spectrumSampleRate = 8000 // 8kHz 单声道足够覆盖人声与主旋律频段
	spectrumFrameMs    = 40   // 25 fps
	spectrumBands      = 32
	spectrumFFTSize    = 1024 // 128ms 窗口 @8kHz
	spectrumHop        = 320  // 40ms 步进
	spectrumHeaderSize = 4 + 2 + 2 + 2 + 4
)

var (
	errSpectrumMagic    = errors.New("spectrum: bad magic")
	errSpectrumTruncated = errors.New("spectrum: truncated")
	errSpectrumBands    = errors.New("spectrum: invalid bands")
)

// spectrumFrame 是一帧的频段能量，长度固定为 spectrumBands，取值 0-255。
type spectrumFrame []byte

// spectrumData 是一首歌的完整频谱。
type spectrumData struct {
	sampleRate int
	frameMs    int
	bands      int
	frames     []spectrumFrame
}

// encode 序列化为 SPC1 二进制。
func (s *spectrumData) encode() []byte {
	buf := make([]byte, spectrumHeaderSize+len(s.frames)*spectrumBands)
	copy(buf[0:4], spectrumMagic)
	binary.LittleEndian.PutUint16(buf[4:6], uint16(s.sampleRate))
	binary.LittleEndian.PutUint16(buf[6:8], uint16(s.frameMs))
	binary.LittleEndian.PutUint16(buf[8:10], uint16(s.bands))
	binary.LittleEndian.PutUint32(buf[10:14], uint32(len(s.frames)))
	off := spectrumHeaderSize
	for _, f := range s.frames {
		copy(buf[off:off+spectrumBands], f)
		off += spectrumBands
	}
	return buf
}

// decodeSpectrum 解析 SPC1 二进制，严格校验长度，避免坏文件导致客户端崩溃。
func decodeSpectrum(buf []byte) (*spectrumData, error) {
	if len(buf) < spectrumHeaderSize {
		return nil, errSpectrumTruncated
	}
	if string(buf[0:4]) != spectrumMagic {
		return nil, errSpectrumMagic
	}
	bands := int(binary.LittleEndian.Uint16(buf[8:10]))
	if bands <= 0 || bands > 256 {
		return nil, errSpectrumBands
	}
	count := int(binary.LittleEndian.Uint32(buf[10:14]))
	need := spectrumHeaderSize + count*bands
	if need > len(buf) {
		return nil, errSpectrumTruncated
	}
	s := &spectrumData{
		sampleRate: int(binary.LittleEndian.Uint16(buf[4:6])),
		frameMs:    int(binary.LittleEndian.Uint16(buf[6:8])),
		bands:      bands,
		frames:     make([]spectrumFrame, count),
	}
	off := spectrumHeaderSize
	for i := 0; i < count; i++ {
		s.frames[i] = append(spectrumFrame(nil), buf[off:off+bands]...)
		off += bands
	}
	return s, nil
}

// fft 迭代版 radix-2 Cooley-Tukey，in-place。n 必须是 2 的幂。
// re/im 长度相等且 >= n；只变换前 n 个元素。
func fft(re, im []float64, n int) {
	if n <= 1 || (n&(n-1)) != 0 {
		return
	}
	// 位反转置换
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			re[i], re[j] = re[j], re[i]
			im[i], im[j] = im[j], im[i]
		}
	}
	// 蝶形运算
	for size := 2; size <= n; size <<= 1 {
		ang := -2 * math.Pi / float64(size)
		wlenRe, wlenIm := math.Cos(ang), math.Sin(ang)
		for i := 0; i < n; i += size {
			wr, wi := 1.0, 0.0
			half := size >> 1
			for j := 0; j < half; j++ {
				uRe, uIm := re[i+j], im[i+j]
				vRe := re[i+j+half]*wr - im[i+j+half]*wi
				vIm := re[i+j+half]*wi + im[i+j+half]*wr
				re[i+j], im[i+j] = uRe+vRe, uIm+vIm
				re[i+j+half], im[i+j+half] = uRe-vRe, uIm-vIm
				wr, wi = wr*wlenRe-wi*wlenIm, wr*wlenIm+wi*wlenRe
			}
		}
	}
}

// hann 汉宁窗，减少频谱泄漏。
func hann(n int) []float64 {
	w := make([]float64, n)
	for i := 0; i < n; i++ {
		w[i] = 0.5 * (1 - math.Cos(2*math.Pi*float64(i)/float64(n-1)))
	}
	return w
}

// bandEdges 生成对数分布的频段边界（FFT bin 索引）。
// 8kHz 采样 / 1024 点 → 每 bin 7.8125Hz；取 40Hz~4000Hz 分 32 段。
func bandEdges(bands, fftSize, sampleRate int) []int {
	edges := make([]int, bands+1)
	minF, maxF := 40.0, 4000.0
	binHz := float64(sampleRate) / float64(fftSize)
	for i := 0; i <= bands; i++ {
		f := minF * math.Pow(maxF/minF, float64(i)/float64(bands))
		idx := int(f/binHz)
		if idx < 1 {
			idx = 1
		}
		if idx > fftSize/2-1 {
			idx = fftSize/2 - 1
		}
		edges[i] = idx
	}
	// 保证严格递增，避免空频段
	for i := 1; i <= bands; i++ {
		if edges[i] <= edges[i-1] {
			edges[i] = edges[i-1] + 1
		}
	}
	return edges
}

// analyzePCM 把单声道 s16le PCM 转成频谱数据。
// pcm 是小端 int16 采样序列；返回按帧归一化的 SPC1 数据。
//
// 两遍扫描：第一遍只求全曲各频段峰值最大值，第二遍量化输出。
// 不保留整首 float64 采样数组，也不保留全部 raw 帧——内存与音频时长无关，
// 代价是 FFT 算两遍（离线生成为主，可接受）。
func analyzePCM(pcm []byte) *spectrumData {
	sampleCount := len(pcm) / 2
	window := hann(spectrumFFTSize)
	edges := bandEdges(spectrumBands, spectrumFFTSize, spectrumSampleRate)
	re := make([]float64, spectrumFFTSize)
	im := make([]float64, spectrumFFTSize)

	frameStarts := make([]int, 0, sampleCount/spectrumHop+1)
	for start := 0; start+spectrumFFTSize <= sampleCount; start += spectrumHop {
		frameStarts = append(frameStarts, start)
	}

	// 第一遍：求全曲峰值最大值，供归一化。
	max := 0.0
	for _, start := range frameStarts {
		for i := 0; i < spectrumFFTSize; i++ {
			v := int16(binary.LittleEndian.Uint16(pcm[(start+i)*2 : (start+i)*2+2]))
			re[i] = float64(v) / 32768.0 * window[i]
			im[i] = 0
		}
		fft(re, im, spectrumFFTSize)
		for b := 0; b < spectrumBands; b++ {
			lo, hi := edges[b], edges[b+1]
			if hi <= lo {
				hi = lo + 1
			}
			peak := 0.0
			for k := lo; k < hi && k < spectrumFFTSize/2; k++ {
				mag := math.Hypot(re[k], im[k])
				if mag > peak {
					peak = mag
				}
			}
			if peak > max {
				max = peak
			}
		}
	}

	logMax := math.Log1p(max * 9)
	s := &spectrumData{
		sampleRate: spectrumSampleRate,
		frameMs:    spectrumFrameMs,
		bands:      spectrumBands,
		frames:     make([]spectrumFrame, len(frameStarts)),
	}
	// 第二遍：重算 FFT 并量化输出。
	for fi, start := range frameStarts {
		for i := 0; i < spectrumFFTSize; i++ {
			v := int16(binary.LittleEndian.Uint16(pcm[(start+i)*2 : (start+i)*2+2]))
			re[i] = float64(v) / 32768.0 * window[i]
			im[i] = 0
		}
		fft(re, im, spectrumFFTSize)
		frame := make(spectrumFrame, spectrumBands)
		for b := 0; b < spectrumBands; b++ {
			lo, hi := edges[b], edges[b+1]
			if hi <= lo {
				hi = lo + 1
			}
			peak := 0.0
			for k := lo; k < hi && k < spectrumFFTSize/2; k++ {
				mag := math.Hypot(re[k], im[k])
				if mag > peak {
					peak = mag
				}
			}
			// 对数压缩提升低能量段可见度，再映射到 0-255。
			norm := 0.0
			if max > 0 {
				norm = math.Log1p(peak*9) / logMax
			}
			val := int(norm * 255)
			if val < 0 {
				val = 0
			}
			if val > 255 {
				val = 255
			}
			frame[b] = byte(val)
		}
		s.frames[fi] = frame
	}
	return s
}

// frameAt 按毫秒取帧，供测试与客户端回放参考。
func (s *spectrumData) frameAt(ms int64) spectrumFrame {
	if len(s.frames) == 0 || s.frameMs <= 0 {
		return nil
	}
	idx := int(ms / int64(s.frameMs))
	if idx < 0 {
		idx = 0
	}
	if idx >= len(s.frames) {
		idx = len(s.frames) - 1
	}
	return s.frames[idx]
}

// 确保 encode 在不同数据上稳定（供测试引用 bytes 包）。
var _ = bytes.Equal
