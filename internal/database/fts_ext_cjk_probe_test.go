package database

import (
	"testing"

	"songloft/internal/models"
)

// 实测：扩展区汉字（U+20000，4 字节 UTF-8）能否被 FTS5 unicode61 索引并命中。
// 若 unicode61 不把它当 token，Go/SQL 扩范围就没有实际意义，需要如实告知作者。
func TestFTSExtendedCJKProbe(t *testing.T) {
	db := openTestDB(t)
	ctx := t.Context()
	s := &models.Song{Title: "𠀀曲", Artist: "测试", Type: models.TypeLocal}
	if err := db.SongRepository().Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	var v string
	if err := db.DB().QueryRowContext(ctx, `SELECT title FROM songs_fts WHERE rowid = ?`, s.ID).Scan(&v); err != nil {
		t.Fatal(err)
	}
	t.Logf("indexed title = %q", v)
	got, err := db.SongRepository().List(ctx, &SongFilter{Keyword: "𠀀"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("search U+20000 hit %d songs", len(got))
	if len(got) == 0 {
		t.Errorf("extended CJK not searchable via FTS (unicode61 limitation)")
	}
}
