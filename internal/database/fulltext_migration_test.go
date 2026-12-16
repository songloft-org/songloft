package database

import (
	"testing"

	"github.com/pressly/goose/v3"
)

// 建一个只跑到指定版本的内存库，用于在 0052 之前插入存量歌曲，再升级验证回填。
func openDBUpTo(t *testing.T, version int64) *SQLiteDB {
	t.Helper()
	sqlDB, err := openSQLite(":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	goose.SetBaseFS(migrationsFS)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatalf("set dialect: %v", err)
	}
	if err := goose.UpTo(sqlDB, "migrations", version); err != nil {
		t.Fatalf("up to %d: %v", version, err)
	}
	return &SQLiteDB{db: sqlDB, queries: nil}
}

// 作者意见 4：测试要覆盖迁移 0052 的存量回填 CTE，而不只是触发器。
// 先在 0051 之前插入一首歌 + 标签 + 参与歌手，再升级到 0052，验证老数据可搜。
func TestFullTextMigrationBackfillsExistingSongs(t *testing.T) {
	db := openDBUpTo(t, 49)
	ctx := t.Context()

	if _, err := db.db.ExecContext(ctx, `INSERT INTO songs (type, title, artist, album) VALUES ('local', '晴天', '周杰伦', '叶惠美')`); err != nil {
		t.Fatalf("insert old song: %v", err)
	}
	if _, err := db.db.ExecContext(ctx, `INSERT INTO song_tags (id, name) VALUES (1, '流行')`); err != nil {
		t.Fatalf("insert tag: %v", err)
	}
	if _, err := db.db.ExecContext(ctx, `INSERT INTO song_tag_links (song_id, tag_id) VALUES (1, 1)`); err != nil {
		t.Fatalf("link tag: %v", err)
	}
	if _, err := db.db.ExecContext(ctx, `INSERT INTO artists (id, name, normalized_key) VALUES (1, '林俊杰', '林俊杰')`); err != nil {
		t.Fatalf("insert artist: %v", err)
	}
	if _, err := db.db.ExecContext(ctx, `INSERT INTO song_artists (song_id, artist_id, role) VALUES (1, 1, 'artist')`); err != nil {
		t.Fatalf("link artist: %v", err)
	}

	if err := goose.Up(db.db, "migrations"); err != nil {
		t.Fatalf("migrate to latest: %v", err)
	}

	// 存量歌曲的五个索引列都应被回填。
	// 切分规则是每个汉字前后各补一个空格，所以相邻汉字之间有两个空格；
	// FTS 的 unicode61 与 Go 侧 strings.Fields 都会归一连续空格。
	for col, want := range map[string]string{
		"title": "晴  天", "artist": "周  杰  伦", "album": "叶  惠  美",
		"tags": "流  行", "artists": "林  俊  杰",
	} {
		var got string
		if err := db.db.QueryRowContext(ctx, `SELECT `+col+` FROM songs_fts WHERE rowid = 1`).Scan(&got); err != nil {
			t.Fatalf("read fts column %s: %v", col, err)
		}
		if got != want {
			t.Errorf("backfill %s = %q, want %q", col, got, want)
		}
	}

	// 跨字段 AND：标题「晴天」+ 标签「流行」，旧 LIKE 整串命中不了，FTS 可以。
	var n int
	if err := db.db.QueryRowContext(ctx, `SELECT count(*) FROM songs_fts WHERE songs_fts MATCH '"晴 天" AND "流 行"'`).Scan(&n); err != nil {
		t.Fatalf("match cross-field: %v", err)
	}
	if n != 1 {
		t.Errorf("cross-field AND backfill match = %d, want 1", n)
	}
}
