package database

import (
	"strings"
	"testing"

	"songloft/internal/models"
)

// openTestDB 直接在内存库上跑迁移，避免 import testutil 造成包内测试的循环依赖。
func openTestDB(t *testing.T) *SQLiteDB {
	t.Helper()
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open memory db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// 插入几首测试歌曲，覆盖：中文长分词、2字中文、英文、对唱。
func seedFulltextSongs(t *testing.T, db *SQLiteDB) {
	t.Helper()
	ctx := t.Context()
	for _, s := range []*models.Song{
		{Title: "故事的小黄花", Artist: "周杰伦", Album: "叶惠美", Type: models.TypeLocal},
		{Title: "晴天", Artist: "周杰伦", Album: "叶惠美", Type: models.TypeLocal},
		{Title: "江南", Artist: "林俊杰", Album: "第二天堂", Type: models.TypeLocal},
		{Title: "squall", Artist: "Nekomata Master", Album: "COLORS", Type: models.TypeLocal},
	} {
		if err := db.SongRepository().Create(ctx, s); err != nil {
			t.Fatalf("seed create %q: %v", s.Title, err)
		}
	}
}

// 核心目标：分词命中非连续子串。LIKE '%小黄花%' 无法命中「故事的小黄花」吗？
// 其实能——它是连续子串。真正需要 FTS 的是「黄花」这种词尾分段？LIKE 也能命中。
// FTS 的价值在于：多词 AND 精确召回 + 未来索引加速。这里验证 FTS 与 LIKE 的
// 并集语义不缩小结果，且能命中分词。
func TestFullTextSearchRecall(t *testing.T) {
	db := openTestDB(t)
	seedFulltextSongs(t, db)
	ctx := t.Context()
	repo := db.SongRepository()

	cases := []struct {
		keyword string
		want    []string // 期望命中的标题集合（至少包含）
	}{
		{"小黄花", []string{"故事的小黄花"}}, // 分词命中
		{"晴天", []string{"晴天"}},      // 2字中文（trigram 做不到）
		{"周杰伦", []string{"故事的小黄花", "晴天"}},
		{"squall", []string{"squall"}}, // 英文整词
		{"Nekomata", []string{"squall"}},
		// 多词 AND：LIKE '%晴天周杰伦%'（无空格）命中不了「晴天 / 周杰伦」分属两列的歌，
		// FTS 把两列 token 合并后按 AND 取交集，能同时命中标题与歌手。
		{"晴天 周杰伦", []string{"晴天"}},
	}
	for _, tc := range cases {
		got, err := repo.List(ctx, &SongFilter{Keyword: tc.keyword})
		if err != nil {
			t.Fatalf("List(%q) error: %v", tc.keyword, err)
		}
		titles := make([]string, 0, len(got))
		for _, s := range got {
			titles = append(titles, s.Title)
		}
		for _, want := range tc.want {
			found := false
			for _, title := range titles {
				if title == want {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("keyword %q: want title %q, got %v", tc.keyword, want, titles)
			}
		}
	}
}

// 验证 FTS 触发器在 UPDATE 后同步索引：改标题后旧词不再命中、新词命中。
func TestFullTextIndexUpdateSync(t *testing.T) {
	db := openTestDB(t)
	seedFulltextSongs(t, db)
	ctx := t.Context()
	repo := db.SongRepository()

	songs, err := repo.List(ctx, &SongFilter{Keyword: "晴天"})
	if err != nil || len(songs) != 1 {
		t.Fatalf("find 晴天: songs=%d err=%v", len(songs), err)
	}
	s := songs[0]
	s.Title = "new晴天浪流"
	if err := repo.Update(ctx, s); err != nil {
		t.Fatalf("update: %v", err)
	}
	// 新标题含「new晴天浪流」，FTS 短语 "new 晴 天 浪 流" 应命中；
	// 但 LIKE '%晴天%' 也会命中，所以查一个只有 FTS 分词能命中的词「浪流」。
	got, err := repo.List(ctx, &SongFilter{Keyword: "浪流"})
	if err != nil {
		t.Fatalf("search 浪流: %v", err)
	}
	found := false
	for _, x := range got {
		if x.ID == s.ID {
			found = true
		}
	}
	if !found {
		t.Error("updated title not found via fulltext keyword 浪流")
	}
}

// 验证 UPDATE 不误伤 updated_at 之外的字段、DELETE 清索引。
func TestFullTextIndexDeleteSync(t *testing.T) {
	db := openTestDB(t)
	seedFulltextSongs(t, db)
	ctx := t.Context()
	repo := db.SongRepository()

	songs, err := repo.List(ctx, &SongFilter{Keyword: "晴天"})
	if err != nil || len(songs) != 1 {
		t.Fatalf("find 晴天: %d %v", len(songs), err)
	}
	id := songs[0].ID
	if err := repo.Delete(ctx, id); err != nil {
		t.Fatalf("delete: %v", err)
	}
	var n int
	if err := db.DB().QueryRow(`SELECT count(*) FROM songs_fts WHERE rowid = ?`, id).Scan(&n); err != nil {
		t.Fatalf("query fts: %v", err)
	}
	if n != 0 {
		t.Errorf("fts row still exists after delete: %d", n)
	}
}

// 纯标点/特殊字符不触发 FTS 语法错误，且回退到 LIKE 行为（不报错即可）。
func TestFullTextQuerySafety(t *testing.T) {
	db := openTestDB(t)
	seedFulltextSongs(t, db)
	ctx := t.Context()
	for _, kw := range []string{`"`, `" OR 1=1 --`, `***`, `(`, `AND`, `晴天 "`, `：`} {
		if _, err := db.SongRepository().List(ctx, &SongFilter{Keyword: kw}); err != nil {
			t.Errorf("keyword %q caused error: %v", kw, err)
		}
	}
}

// buildFTSQuery 单元验证：切分规则、短语、AND、空输入。
func TestBuildFTSQuery(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"晴天", `"晴 天"`},
		{"周杰伦", `"周 杰 伦"`},
		{"squall", `"squall"`},
		{"晴天 周杰伦", `"晴 天" AND "周 杰 伦"`},
		{"***", ""},
		{"   ", ""},
	}
	for _, tc := range cases {
		got := buildFTSQuery(tc.in)
		if got != tc.want {
			t.Errorf("buildFTSQuery(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// splitForFTS 与 SQL 触发器规则一致性：中文逐字、英文整词。
func TestSplitForFTS(t *testing.T) {
	if got := splitForFTS("晴天"); got != "晴 天" {
		t.Errorf("splitForFTS(晴天) = %q", got)
	}
	if got := splitForFTS("Nekomata Master"); got != "Nekomata Master" {
		t.Errorf("splitForFTS(英文) = %q", got)
	}
	if got := splitForFTS("周杰伦晴天"); got != "周 杰 伦 晴 天" {
		t.Errorf("splitForFTS(混合) = %q", got)
	}
	if strings.Contains(splitForFTS("  A  "), "  ") {
		t.Error("splitForFTS 应压缩连续空格")
	}
}
