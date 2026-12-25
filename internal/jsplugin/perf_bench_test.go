package jsplugin

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"songloft/internal/models"
)

// 性能基准（临时）：验证流式响应 / 转码读回路径在妙播场景下的真实开销。
// 妙播链路：手机 TCP 推流 → transcode.write → transcode.read → N 路 stream.write。

func newBenchBridgeHandler(b *testing.B) *BridgeHandler {
	b.Helper()
	plugin := &models.JSPlugin{EntryPath: "bench-plugin"}
	scheduler := NewServiceScheduler(1)
	b.Cleanup(func() { scheduler.Close() })
	svc := &JSService{plugin: plugin, scheduler: scheduler}
	if err := scheduler.RegisterService(plugin.EntryPath, &discardHandler{}, 64); err != nil {
		b.Fatalf("RegisterService: %v", err)
	}
	h := NewBridgeHandler(svc, b.TempDir(), nil, nil, nil, nil, nil, nil, "", "", "")
	b.Cleanup(h.Cleanup)
	return h
}

// liveBenchStream 在真实 HTTP 连接上建立一条流式响应，客户端持续 drain，
// handler 保持不返回（与真实流式响应一致）。
func liveBenchStream(b *testing.B, h *BridgeHandler) *managedResponseStream {
	b.Helper()
	streamCh := make(chan *managedResponseStream, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := h.nextResponseStreamID()
		stream := h.registerPendingResponseStream(id, w)
		if stream == nil {
			streamCh <- nil
			return
		}
		if _, err := h.handleResponseStream("response.streamOpen", fmt.Sprintf(`{"requestId":%q}`, id)); err != nil {
			streamCh <- nil
			return
		}
		respond := fmt.Sprintf(`{"requestId":%q,"status":200,"headers":{"Content-Type":"audio/mpeg"}}`, id)
		if _, err := h.handleResponseStream("response.streamRespond", respond); err != nil {
			streamCh <- nil
			return
		}
		streamCh <- stream
		<-release
	}))
	b.Cleanup(func() {
		close(release)
		srv.Close()
	})

	resp, err := http.Get(srv.URL)
	if err != nil {
		b.Fatalf("GET: %v", err)
	}
	b.Cleanup(func() { _ = resp.Body.Close() })
	go func() { _, _ = io.Copy(io.Discard, resp.Body) }()

	stream := <-streamCh
	if stream == nil {
		b.Fatal("stream not established")
	}
	return stream
}

// BenchmarkResponseStreamWrite 纯写路径（payload 已解码）：真实 TCP + 每块 Flush。
func BenchmarkResponseStreamWrite(b *testing.B) {
	for _, size := range []int{576, 4096, 16 << 10} {
		b.Run(fmt.Sprintf("%dB", size), func(b *testing.B) {
			h := newBenchBridgeHandler(b)
			stream := liveBenchStream(b, h)
			payload := make([]byte, size)
			b.SetBytes(int64(size))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := stream.resp.write(payload); err != nil {
					b.Fatalf("write: %v", err)
				}
			}
		})
	}
}

// BenchmarkResponseStreamWriteViaBridge 完整 bridge 路径：JSON 解析（含当前的双重
// Unmarshal）+ base64 解码 + 写。
func BenchmarkResponseStreamWriteViaBridge(b *testing.B) {
	for _, size := range []int{576, 16 << 10} {
		b.Run(fmt.Sprintf("%dB", size), func(b *testing.B) {
			h := newBenchBridgeHandler(b)
			stream := liveBenchStream(b, h)
			encoded := base64.StdEncoding.EncodeToString(make([]byte, size))
			payload := fmt.Sprintf(`{"requestId":%q,"data":%q}`, stream.resp.id, encoded)
			b.SetBytes(int64(size))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := h.handleResponseStream("response.streamWrite", payload); err != nil {
					b.Fatalf("streamWrite: %v", err)
				}
			}
		})
	}
}

// BenchmarkResponseStreamFanout8Serial 8 路 fanout（串行，对应 JS Promise.all 的
// Go 侧最坏情况）：同一 payload 写 8 条流。
func BenchmarkResponseStreamFanout8Serial(b *testing.B) {
	for _, size := range []int{576, 16 << 10} {
		b.Run(fmt.Sprintf("%dB", size), func(b *testing.B) {
			h := newBenchBridgeHandler(b)
			streams := make([]*managedResponseStream, 8)
			for i := range streams {
				streams[i] = liveBenchStream(b, h)
			}
			payload := make([]byte, size)
			b.SetBytes(int64(size * 8))
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				for _, s := range streams {
					if err := s.resp.write(payload); err != nil {
						b.Fatalf("write: %v", err)
					}
				}
			}
		})
	}
}

// BenchmarkStreamWriteJSONParse 量化 streamWrite 的双重 json.Unmarshal 成本：
// double = 当前实现（解析两次整个 payload），single = 只解析一次。
func BenchmarkStreamWriteJSONParse(b *testing.B) {
	for _, size := range []int{576, 16 << 10} {
		data := fmt.Sprintf(`{"requestId":"bench-sreq-1","data":%q}`,
			base64.StdEncoding.EncodeToString(make([]byte, size)))
		b.Run(fmt.Sprintf("%dB-double", size), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for i := 0; i < b.N; i++ {
				var p struct {
					RequestID string `json:"requestId"`
					Data      string `json:"data"`
				}
				_ = json.Unmarshal([]byte(data), &p)
				var q struct {
					RequestID string `json:"requestId"`
				}
				_ = json.Unmarshal([]byte(data), &q)
			}
		})
		b.Run(fmt.Sprintf("%dB-single", size), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for i := 0; i < b.N; i++ {
				var p struct {
					RequestID string `json:"requestId"`
					Data      string `json:"data"`
				}
				_ = json.Unmarshal([]byte(data), &p)
			}
		})
	}
}

// BenchmarkTranscodeReadEncode transcodeRead 的返回编码：current = base64 +
// json.Marshal(map) + string()，optimized = strings.Builder 手写帧。
func BenchmarkTranscodeReadEncode(b *testing.B) {
	for _, size := range []int{576, 16 << 10} {
		chunk := make([]byte, size)
		b.Run(fmt.Sprintf("%dB-current", size), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(size))
			for i := 0; i < b.N; i++ {
				result, _ := json.Marshal(map[string]any{
					"done": false,
					"data": base64.StdEncoding.EncodeToString(chunk),
				})
				_ = string(result)
			}
		})
		b.Run(fmt.Sprintf("%dB-optimized", size), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(size))
			var sb strings.Builder
			for i := 0; i < b.N; i++ {
				sb.Reset()
				sb.Grow(base64.StdEncoding.EncodedLen(len(chunk)) + 32)
				sb.WriteString(`{"done":false,"data":"`)
				sb.WriteString(base64.StdEncoding.EncodeToString(chunk))
				sb.WriteString(`"}`)
				_ = sb.String()
			}
		})
	}
}

// makeBenchWAV 生成 16bit/48kHz/立体声正弦波 WAV，用于喂 FFmpeg stdin。
func makeBenchWAV(d time.Duration) []byte {
	const rate = 48000
	samples := int(d.Seconds() * rate)
	dataLen := samples * 4 // 16bit × 2ch
	buf := make([]byte, 44+dataLen)
	copy(buf[0:], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:], uint32(36+dataLen))
	copy(buf[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(buf[16:], 16)
	binary.LittleEndian.PutUint16(buf[20:], 1)
	binary.LittleEndian.PutUint16(buf[22:], 2)
	binary.LittleEndian.PutUint32(buf[24:], rate)
	binary.LittleEndian.PutUint32(buf[28:], rate*4)
	binary.LittleEndian.PutUint16(buf[32:], 4)
	binary.LittleEndian.PutUint16(buf[34:], 16)
	copy(buf[36:], "data")
	binary.LittleEndian.PutUint32(buf[40:], uint32(dataLen))
	for i := 0; i < samples; i++ {
		v := uint16(int16(8000 * math.Sin(2*math.Pi*440*float64(i)/rate)))
		binary.LittleEndian.PutUint16(buf[44+i*4:], v)
		binary.LittleEndian.PutUint16(buf[46+i*4:], v)
	}
	return buf
}

// TestPerfFFmpegChunkDistribution 实测 FFmpeg stdout 在宿主转码参数下的真实分块粒度：
// readStdout 每次 Read 拿到多少字节、每秒多少次。这决定 bridge 往返的真实频率。
func TestPerfFFmpegChunkDistribution(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not available")
	}
	for _, tc := range []struct {
		name  string
		flush bool
	}{{"flush_packets", true}, {"no_flush", false}} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{
				"-hide_banner", "-loglevel", "error", "-nostdin",
				"-f", "wav", "-i", "pipe:0",
				"-map", "0:a:0", "-vn",
				"-c:a", "libmp3lame", "-b:a", "192k",
				"-ar", "48000", "-ac", "2",
				"-write_xing", "0", "-id3v2_version", "0",
			}
			if tc.flush {
				args = append(args, "-flush_packets", "1")
			}
			args = append(args, "-f", "mp3", "pipe:1")

			cmd := exec.Command(ffmpeg, args...)
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatalf("StdinPipe: %v", err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatalf("StdoutPipe: %v", err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatalf("Start: %v", err)
			}
			go func() {
				_, _ = stdin.Write(makeBenchWAV(3 * time.Second))
				_ = stdin.Close()
			}()

			buf := make([]byte, 16<<10)
			var reads, total, maxChunk int
			start := time.Now()
			for {
				n, readErr := stdout.Read(buf)
				if n > 0 {
					reads++
					total += n
					if n > maxChunk {
						maxChunk = n
					}
				}
				if readErr != nil {
					break
				}
			}
			elapsed := time.Since(start)
			_ = cmd.Wait()

			if reads == 0 {
				t.Fatal("no output")
			}
			t.Logf("reads=%d total=%dB avg=%dB max=%dB elapsed=%s reads/s=%.1f",
				reads, total, total/reads, maxChunk, elapsed.Round(time.Millisecond),
				float64(reads)/elapsed.Seconds())
		})
	}
}

// broadcastBenchJS 与 fanoutBenchJS 完全相同的负载，但每块用一次 broadcast 写全部流。
const broadcastBenchJS = `
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() {};
globalThis.__streams = [];
globalThis.__started = false;
globalThis.__payload = 'A'.repeat(%d);

globalThis.onHTTPRequest = async function(req) {
    if (req.path === '/live/bench.mp3') {
        var s = req.createStream({ writeTimeoutMs: 15000 });
        await s.respond({ status: 200, headers: { 'Content-Type': 'audio/mpeg' } });
        globalThis.__streams.push(s);
        if (globalThis.__streams.length === %d && !globalThis.__started) {
            globalThis.__started = true;
            setTimeout(async function() {
                try {
                    for (var i = 0; i < %d; i++) {
                        await globalThis.__streams[0].broadcast(
                            globalThis.__streams, globalThis.__payload, { base64: true });
                    }
                    for (var j = 0; j < globalThis.__streams.length; j++) {
                        await globalThis.__streams[j].end();
                    }
                } catch (e) {
                    console.error('broadcast error: ' + e);
                }
                globalThis.__streams = [];
                globalThis.__started = false;
            }, 20);
        }
        return s;
    }
    return { statusCode: 404, body: 'not found' };
};
`

// TestPerfQuickJSStreamBroadcast 与 TestPerfQuickJSStreamFanout 同负载，逐路 write
// 换成 broadcast；per-fan-write 按 fans×blocks 归一化，可直接对比。
func TestPerfQuickJSStreamBroadcast(t *testing.T) {
	if testing.Short() {
		t.Skip("perf test")
	}
	for _, cfg := range []struct {
		name   string
		fans   int
		blocks int
		b64Len int
	}{
		{"1fan-576B", 1, 200, 768},
		{"8fan-576B", 8, 100, 768},
		{"1fan-16KiB", 1, 50, 21848},
		{"8fan-16KiB", 8, 30, 21848},
	} {
		t.Run(cfg.name, func(t *testing.T) {
			js := fmt.Sprintf(broadcastBenchJS, cfg.b64Len, cfg.fans, cfg.blocks)
			router := loadHostCapPlugin(t, "perf-bcast", js, nil, "")
			server := httptest.NewServer(router)
			defer server.Close()

			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			start := time.Now()

			var wg sync.WaitGroup
			errs := make([]error, cfg.fans)
			for i := 0; i < cfg.fans; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					resp, err := http.Get(server.URL + "/api/v1/jsplugin/perf-bcast/live/bench.mp3")
					if err != nil {
						errs[i] = err
						return
					}
					defer resp.Body.Close()
					_, errs[i] = io.Copy(io.Discard, resp.Body)
				}(i)
			}
			wg.Wait()
			elapsed := time.Since(start)
			runtime.ReadMemStats(&after)

			for i, err := range errs {
				if err != nil {
					t.Fatalf("fan %d: %v", i, err)
				}
			}
			fanWrites := cfg.fans * cfg.blocks
			allocated := after.TotalAlloc - before.TotalAlloc
			t.Logf("broadcasts=%d fan-writes=%d elapsed=%s per-broadcast=%s per-fan-write=%s alloc=%.1f MiB per-fan-write-alloc=%.0f B",
				cfg.blocks, fanWrites, elapsed.Round(time.Millisecond),
				(elapsed / time.Duration(cfg.blocks)).Round(time.Nanosecond),
				(elapsed / time.Duration(fanWrites)).Round(time.Nanosecond),
				float64(allocated)/(1<<20),
				float64(allocated)/float64(fanWrites))
		})
	}
}

// fanoutBenchJS 妙播式 fanout：集齐 FANS 条流后，在定时器里循环 BLOCKS 次，
// 每次用 Promise.all 写全部流（base64 透传）。
const fanoutBenchJS = `
globalThis.onInit = async function() {};
globalThis.onDeinit = async function() {};
globalThis.__streams = [];
globalThis.__started = false;
globalThis.__payload = 'A'.repeat(%d);

globalThis.onHTTPRequest = async function(req) {
    if (req.path === '/live/bench.mp3') {
        var s = req.createStream({ writeTimeoutMs: 15000 });
        await s.respond({ status: 200, headers: { 'Content-Type': 'audio/mpeg' } });
        globalThis.__streams.push(s);
        if (globalThis.__streams.length === %d && !globalThis.__started) {
            globalThis.__started = true;
            setTimeout(async function() {
                try {
                    for (var i = 0; i < %d; i++) {
                        await Promise.all(globalThis.__streams.map(function(st) {
                            return st.write(globalThis.__payload, { base64: true });
                        }));
                    }
                    for (var j = 0; j < globalThis.__streams.length; j++) {
                        await globalThis.__streams[j].end();
                    }
                } catch (e) {
                    console.error('fanout error: ' + e);
                }
                globalThis.__streams = [];
                globalThis.__started = false;
            }, 20);
        }
        return s;
    }
    return { statusCode: 404, body: 'not found' };
};
`

// TestPerfQuickJSStreamFanout 端到端测量：JS → bridge → Go → socket 一次
// stream.write 的真实成本（含 QuickJS 的 JSON.stringify/parse 与 Promise 调度）。
func TestPerfQuickJSStreamFanout(t *testing.T) {
	if testing.Short() {
		t.Skip("perf test")
	}
	for _, cfg := range []struct {
		name   string
		fans   int
		blocks int
		b64Len int
	}{
		{"1fan-576B", 1, 200, 768},
		{"8fan-576B", 8, 100, 768},
		{"1fan-16KiB", 1, 50, 21848},
		{"8fan-16KiB", 8, 30, 21848},
	} {
		t.Run(cfg.name, func(t *testing.T) {
			js := fmt.Sprintf(fanoutBenchJS, cfg.b64Len, cfg.fans, cfg.blocks)
			router := loadHostCapPlugin(t, "perf-fanout", js, nil, "")
			server := httptest.NewServer(router)
			defer server.Close()

			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			start := time.Now()

			var wg sync.WaitGroup
			errs := make([]error, cfg.fans)
			for i := 0; i < cfg.fans; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					resp, err := http.Get(server.URL + "/api/v1/jsplugin/perf-fanout/live/bench.mp3")
					if err != nil {
						errs[i] = err
						return
					}
					defer resp.Body.Close()
					_, errs[i] = io.Copy(io.Discard, resp.Body)
				}(i)
			}
			wg.Wait()
			elapsed := time.Since(start)
			runtime.ReadMemStats(&after)

			for i, err := range errs {
				if err != nil {
					t.Fatalf("fan %d: %v", i, err)
				}
			}
			writes := cfg.fans * cfg.blocks
			allocated := after.TotalAlloc - before.TotalAlloc
			t.Logf("writes=%d elapsed=%s per-write=%s alloc=%.1f MiB per-write-alloc=%.0f B",
				writes, elapsed.Round(time.Millisecond),
				(elapsed / time.Duration(writes)).Round(time.Nanosecond),
				float64(allocated)/(1<<20),
				float64(allocated)/float64(writes))
		})
	}
}
