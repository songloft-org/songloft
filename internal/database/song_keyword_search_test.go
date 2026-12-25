package database

import (
	"context"
	"slices"
	"testing"

	"songloft/internal/models"
)

// seedKeywordSongs 造覆盖五个搜索字段（title/artist/album/标签/参与歌手）的歌曲。
func seedKeywordSongs(t *testing.T, db DB) {
	t.Helper()
	ctx := context.Background()

	songs := []*models.Song{
		{Type: models.TypeLocal, Title: "晴天", Artist: "周杰伦", Album: "叶惠美", FilePath: "/m/1.mp3"},
		{Type: models.TypeLocal, Title: "故事的小黄花", Artist: "周杰伦", Album: "叶惠美", FilePath: "/m/2.mp3"},
		{Type: models.TypeLocal, Title: "江南", Artist: "林俊杰", Album: "第二天堂", FilePath: "/m/3.mp3"},
		{Type: models.TypeLocal, Title: "squall", Artist: "Nekomata Master", Album: "COLORS", FilePath: "/m/4.mp3"},
		{Type: models.TypeLocal, Title: "对唱", Artist: "Alice & Bob", Album: "", FilePath: "/m/5.mp3"},
		{Type: models.TypeLocal, Title: "AC/DC", Artist: "AC/DC", Album: "Rock", FilePath: "/m/6.mp3"},
	}
	if err := db.SongRepository().BatchCreate(ctx, songs); err != nil {
		t.Fatalf("BatchCreate: %v", err)
	}

	// 参与歌手走 song_artists 关联表；「对唱」写入两位主唱，验证多值歌手仍可被单关键词命中。
	ar := db.SongArtistRepository()
	single := []struct {
		song *models.Song
		name string
	}{
		{songs[0], "周杰伦"},
		{songs[1], "周杰伦"},
		{songs[2], "林俊杰"},
		{songs[3], "Nekomata Master"},
		{songs[5], "AC/DC"},
	}
	for _, s := range single {
		if err := ar.SetSongArtists(ctx, s.song.ID, []models.ArtistInput{
			{Name: s.name, Role: models.ArtistRoleArtist},
		}); err != nil {
			t.Fatalf("SetSongArtists %q: %v", s.song.Title, err)
		}
	}
	if err := ar.SetSongArtists(ctx, songs[4].ID, []models.ArtistInput{
		{Name: "Alice", Role: models.ArtistRoleArtist, Position: 0},
		{Name: "Bob", Role: models.ArtistRoleArtist, Position: 1},
	}); err != nil {
		t.Fatalf("SetSongArtists 对唱: %v", err)
	}

	tr := db.SongTagRepository()
	tagIDs := make(map[string]int64, 2)
	for _, name := range []string{"流行", "摇滚"} {
		id, err := tr.Create(ctx, name, "")
		if err != nil {
			t.Fatalf("create tag %q: %v", name, err)
		}
		tagIDs[name] = id
	}
	// 「晴天」挂两个标签，用来验证跨标签边界不会误命中（「行摇」不存在于任何字段）。
	if err := tr.SetSongTags(ctx, songs[0].ID, []int64{tagIDs["流行"], tagIDs["摇滚"]}); err != nil {
		t.Fatalf("SetSongTags 晴天: %v", err)
	}
	if err := tr.SetSongTags(ctx, songs[1].ID, []int64{tagIDs["流行"]}); err != nil {
		t.Fatalf("SetSongTags 故事的小黄花: %v", err)
	}
}

// TestSongKeywordSearch 验证关键词搜索：单关键词行为不变，多词按空白拆分后跨字段取交集。
func TestSongKeywordSearch(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	seedKeywordSongs(t, db)
	repo := db.SongRepository()
	ctx := context.Background()

	cases := []struct {
		keyword string
		want    []string
	}{
		// 单关键词：五个字段各自命中，与旧行为一致。
		{"晴天", []string{"晴天"}},
		{"林俊杰", []string{"江南"}},
		{"叶惠美", []string{"晴天", "故事的小黄花"}},
		{"摇滚", []string{"晴天"}},
		{"Bob", []string{"对唱"}},
		{"squall", []string{"squall"}},
		// 整串连续子串仍然命中：结果集是旧行为的超集，不丢旧结果。
		{"故事的小黄花", []string{"故事的小黄花"}},
		{"AC/DC", []string{"AC/DC"}},
		{"叶惠美 周杰伦", []string{"晴天", "故事的小黄花"}},
		// 含空格的整串连续出现在同一字段时仍必须命中（超集性的直接断言）。
		{"Alice & Bob", []string{"对唱"}},
		// 多词跨字段 AND：整串 LIKE 搜不到的组合现在能命中。
		{"晴天 摇滚", []string{"晴天"}},
		{"晴天 流行", []string{"晴天"}},
		{"周杰伦 晴天", []string{"晴天"}},
		{"周杰伦 晴天 摇滚", []string{"晴天"}},
		{"AC DC", []string{"AC/DC"}},
		// 词序无关。
		{"摇滚 晴天", []string{"晴天"}},
		// 标签维度的多词 AND：两个标签分别命中同一首歌。
		{"流行 摇滚", []string{"晴天"}},
		// 跨标签边界不误命中：晴天有「流行」「摇滚」两个标签，但「行摇」不在任何字段里。
		{"行摇", nil},
		// 纯空白关键词退回整串条件，不返回全部歌曲。
		{"   ", nil},
		// 词数上限：只取前 5 个词，第 6 个词不参与检索。
		{"晴天 周杰伦 叶惠美 流行 摇滚 江南", []string{"晴天"}},
	}

	for _, tc := range cases {
		got, err := repo.List(ctx, &SongFilter{Keyword: tc.keyword})
		if err != nil {
			t.Fatalf("List(%q): %v", tc.keyword, err)
		}
		titles := make([]string, 0, len(got))
		for _, s := range got {
			titles = append(titles, s.Title)
		}
		slices.Sort(titles)
		want := slices.Clone(tc.want)
		slices.Sort(want)
		if !slices.Equal(titles, want) {
			t.Errorf("keyword %q: got %v, want %v", tc.keyword, titles, want)
		}
	}
}

// TestSongKeywordCountMatchesList 验证 Count / ListIDs 与 List 共享同一套关键词条件。
func TestSongKeywordCountMatchesList(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	seedKeywordSongs(t, db)
	repo := db.SongRepository()
	ctx := context.Background()

	for _, keyword := range []string{"晴天", "晴天 摇滚", "周杰伦 晴天", "行摇", "叶惠美 周杰伦"} {
		list, err := repo.List(ctx, &SongFilter{Keyword: keyword})
		if err != nil {
			t.Fatalf("List(%q): %v", keyword, err)
		}
		count, err := repo.Count(ctx, &SongFilter{Keyword: keyword})
		if err != nil {
			t.Fatalf("Count(%q): %v", keyword, err)
		}
		if int64(len(list)) != count {
			t.Errorf("keyword %q: List 返回 %d 首，Count 返回 %d", keyword, len(list), count)
		}
		ids, err := repo.ListIDs(ctx, &SongFilter{Keyword: keyword})
		if err != nil {
			t.Fatalf("ListIDs(%q): %v", keyword, err)
		}
		if int64(len(ids)) != count {
			t.Errorf("keyword %q: ListIDs 返回 %d 首，Count 返回 %d", keyword, len(ids), count)
		}
	}
}

// TestSongKeywordWithTypeFilter 验证关键词与类型过滤叠加时仍按词取交集。
func TestSongKeywordWithTypeFilter(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	seedKeywordSongs(t, db)
	repo := db.SongRepository()
	ctx := context.Background()

	if err := repo.Create(ctx, &models.Song{
		Type: models.TypeRemote, Title: "晴天", Artist: "周杰伦", URL: "https://example.com/1.mp3",
	}); err != nil {
		t.Fatalf("create remote song: %v", err)
	}

	got, err := repo.List(ctx, &SongFilter{Type: models.TypeLocal, Keyword: "晴天 周杰伦"})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 1 || got[0].Title != "晴天" || got[0].Type != models.TypeLocal {
		t.Fatalf("expected only the local 晴天, got %+v", got)
	}
}

// TestSongKeywordListRandom 验证 ListRandom 同样按词取交集。
func TestSongKeywordListRandom(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	seedKeywordSongs(t, db)
	repo := db.SongRepository()
	ctx := context.Background()

	got, err := repo.ListRandom(ctx, &SongFilter{Keyword: "晴天 摇滚", Limit: 10})
	if err != nil {
		t.Fatalf("ListRandom: %v", err)
	}
	if len(got) != 1 || got[0].Title != "晴天" {
		t.Fatalf("ListRandom: got %d songs, want only 晴天", len(got))
	}
}

// TestSongKeywordWithCursor 验证游标分页路径同样按词取交集，且翻页不重复。
func TestSongKeywordWithCursor(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	seedKeywordSongs(t, db)
	repo := db.SongRepository()
	ctx := context.Background()

	first, err := repo.List(ctx, &SongFilter{Keyword: "晴天 周杰伦", Cursor: &SongCursor{}, Limit: 10})
	if err != nil {
		t.Fatalf("List first page: %v", err)
	}
	if len(first) != 1 || first[0].Title != "晴天" {
		t.Fatalf("first page: got %d songs, want only 晴天", len(first))
	}

	last := first[len(first)-1]
	next, err := repo.List(ctx, &SongFilter{
		Keyword: "晴天 周杰伦",
		Cursor:  &SongCursor{AddedAt: last.AddedAt, ID: last.ID},
		Limit:   10,
	})
	if err != nil {
		t.Fatalf("List next page: %v", err)
	}
	if len(next) != 0 {
		t.Fatalf("next page: got %d songs, want none", len(next))
	}
}
