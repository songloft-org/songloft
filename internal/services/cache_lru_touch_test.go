package services

import (
	"path/filepath"
	"testing"
	"time"
)

// TestTouchLRUCacheRecordsAccess 缓存命中必须更新访问时间，
// 否则 EvictLRU 只是按文件创建时间淘汰，热门老歌会先被删。
func TestTouchLRUCacheRecordsAccess(t *testing.T) {
	cs := newTestCacheService(t.TempDir(), "", "")
	cs.lruIndex = make(map[string]time.Time)

	path := filepath.Join(cs.getCacheDir(), "songhash.mp3")
	cs.touchLRUCache(path)

	got, ok := cs.lruIndex["songhash"]
	if !ok {
		t.Fatal("touchLRUCache should add an index entry")
	}
	if time.Since(got) > time.Minute {
		t.Errorf("access time should be recent, got %v", got)
	}
}
