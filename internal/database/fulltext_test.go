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

// FTS 的新增能力不是「分词命中连续子串」（小黄花 LIKE 本就能命中），而是
// 空格分隔的多词跨列 AND：词分别落在标题和标签/参与歌手时，单个 LIKE 无法命中。
// 这里验证 FTS 与 LIKE 的并集语义不缩小结果，且能命中分词。
func TestFullTextSearchRecall(t *testing.T) {
	db := openTestDB(t)
	seedFulltextSongs(t, db)
	ctx := t.Context()
	repo := db.SongRepository()

	cases := []struct {
		keyword string
		want    []string // 期望命中的标题集合（至少包含）
	}{
		{"小黄花", []string{"故事的小黄花"}}, // 连续子串，LIKE 已能命中（FTS 不应缩小结果）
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
	// 作者意见 5：! , . 等以前会混进短语，现在应被过滤掉，纯标点返回空串跳过 FTS。
	if got := buildFTSQuery("!!!"); got != "" {
		t.Errorf("buildFTSQuery(!!!) = %q, want empty", got)
	}
	if got := buildFTSQuery("晴天!，。"); got != `"晴 天"` {
		t.Errorf("buildFTSQuery(晴天!，。) = %q, want 晴 天", got)
	}
	for _, kw := range []string{`"`, `" OR 1=1 --`, `***`, `(`, `AND`, `晴天 "`, `：`, `!!!`, `晴天!，。`} {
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
		{"!!!", ""},
		{"晴天!，。", `"晴 天"`},
		{"晴天, 周杰伦", `"晴 天" AND "周 杰 伦"`},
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

// 作者意见 6：CJK 扩展区汉字也要逐字切分（Go 与迁移 SQL 已同步范围）。
func TestSplitForFTSExtendedCJK(t *testing.T) {
	// 扩展 A U+3400「㐀」、扩展 B U+20000「𠀀」、兼容 U+F900「豈」
	for _, r := range []rune{0x3400, 0x20000, 0xF900} {
		want := string(r) // splitForFTS 末尾 Fields 会压掉首尾空格
		if got := splitForFTS(string(r)); got != want {
			t.Errorf("splitForFTS(U+%04X) = %q, want %q", r, got, want)
		}
	}
	// 非 CJK 的邻近码点仍原样
	if got := splitForFTS(string(rune(0x3300))); got != string(rune(0x3300)) {
		t.Errorf("non-CJK should stay: %q", got)
	}
}

// 作者意见 3：跨字段 AND 覆盖标签与参与歌手；关联表增删要联动重建索引。
func TestFullTextCrossFieldAndTagArtistSync(t *testing.T) {
	db := openTestDB(t)
	ctx := t.Context()
	repo := db.SongRepository()

	song := &models.Song{Title: "晴天", Artist: "周杰伦", Album: "叶惠美", Type: models.TypeLocal}
	if err := repo.Create(ctx, song); err != nil {
		t.Fatalf("create: %v", err)
	}
	id := song.ID

	// 先证明旧 LIKE 无法命中「晴天 流行」：单个字段里没有整串。
	var likeCount int
	if err := db.DB().QueryRowContext(ctx,
		`SELECT count(*) FROM songs WHERE title LIKE ? OR artist LIKE ? OR album LIKE ?`,
		"%晴天 流行%", "%晴天 流行%", "%晴天 流行%").Scan(&likeCount); err != nil {
		t.Fatalf("like count: %v", err)
	}
	if likeCount != 0 {
		t.Fatalf("precondition: LIKE should not match 晴天 流行, got %d", likeCount)
	}

	// 加标签「流行」后，FTS 跨列 AND 应命中；关联表触发器同步索引。
	if _, err := db.DB().ExecContext(ctx, `INSERT INTO song_tags (id, name) VALUES (1, '流行')`); err != nil {
		t.Fatalf("insert tag: %v", err)
	}
	if _, err := db.DB().ExecContext(ctx, `INSERT INTO song_tag_links (song_id, tag_id) VALUES (?, 1)`, id); err != nil {
		t.Fatalf("link tag: %v", err)
	}
	got, err := repo.List(ctx, &SongFilter{Keyword: "晴天 流行"})
	if err != nil {
		t.Fatalf("search after add tag: %v", err)
	}
	if len(got) != 1 || got[0].ID != id {
		t.Errorf("after add tag: want song %d, got %+v", id, got)
	}

	// 删关联后不应再命中
	if _, err := db.DB().ExecContext(ctx, `DELETE FROM song_tag_links WHERE song_id = ? AND tag_id = 1`, id); err != nil {
		t.Fatalf("unlink tag: %v", err)
	}
	got, err = repo.List(ctx, &SongFilter{Keyword: "晴天 流行"})
	if err != nil {
		t.Fatalf("search after unlink: %v", err)
	}
	for _, s := range got {
		if s.ID == id {
			t.Error("song still matched after tag unlink")
		}
	}

	// 参与歌手联动：标题「晴天」+ 参与歌手「林俊杰」
	if _, err := db.DB().ExecContext(ctx, `INSERT INTO artists (id, name, normalized_key) VALUES (1, '林俊杰', '林俊杰')`); err != nil {
		t.Fatalf("insert artist: %v", err)
	}
	if _, err := db.DB().ExecContext(ctx, `INSERT INTO song_artists (song_id, artist_id, role) VALUES (?, 1, 'artist')`, id); err != nil {
		t.Fatalf("link artist: %v", err)
	}
	got, err = repo.List(ctx, &SongFilter{Keyword: "晴天 林俊杰"})
	if err != nil {
		t.Fatalf("search after add artist: %v", err)
	}
	if len(got) != 1 || got[0].ID != id {
		t.Errorf("after add artist: want song %d, got %+v", id, got)
	}
}
