-- +goose Up
-- 歌曲全文搜索索引：FTS5 + 中文逐字切分。
--
-- 背景：原 keyword 搜索走 LIKE，覆盖 title/artist/album/tag/参与歌手 的连续子串。
-- 本迁移新增 FTS5 虚表（unicode61 + 中文逐字切分），提供 LIKE 做不到的事：
--   「空格分隔的多个词跨列 AND」——如标题含「晴天」、标签含「流行」时搜
--   「晴天 流行」能命中。连续子串（如「小黄花」命中「故事的小黄花」）LIKE
--   本就能命中，不算新增能力（作者静态审查意见 2）。
--
-- 为什么不用 trigram：trigram 要求词长 >=3 字符，2 字中文（「晴天」）漏检；
-- 逐字切分对任意长度中文成立，unicode61 在 modernc 与 mattn/go-sqlite3
-- 两个驱动上均为内建，无需注册自定义函数。
--
-- 索引列与 songs 同步由触发器维护，标签/参与歌手是多对多关联，关联表变化时
-- 也重建该歌曲的索引行（作者意见 3）。存量数据在迁移时一次性回填（意见 4）。
-- CJK 判断用码点范围，覆盖扩展 A/B..H，与 Go fulltext.go 的 isCJK 一致（意见 6）。

-- +goose StatementBegin
CREATE VIRTUAL TABLE IF NOT EXISTS songs_fts USING fts5(
  title, artist, album, tags, artists,
  tokenize='unicode61'
);
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS songs_fts_ai AFTER INSERT ON songs BEGIN
  DELETE FROM songs_fts WHERE rowid = new.id;
  INSERT INTO songs_fts(rowid, title, artist, album, tags, artists)
  WITH RECURSIVE songs_src(id, title, artist, album) AS (SELECT new.id, new.title, new.artist, new.album),
  seeds(rowid, col, rest, acc) AS (
    SELECT id, 'title', ifnull(title,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artist', ifnull(artist,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'album', ifnull(album,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'tags', ifnull((SELECT group_concat(t.name, ' ') FROM song_tag_links l JOIN song_tags t ON t.id=l.tag_id WHERE l.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artists', ifnull((SELECT group_concat(a.name, ' ') FROM song_artists sa JOIN artists a ON a.id=sa.artist_id WHERE sa.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT rowid, col,
           substr(rest, 2),
           acc || CASE WHEN (unicode(substr(rest,1,1)) BETWEEN 0x3400 AND 0x9FFF
              OR unicode(substr(rest,1,1)) BETWEEN 0xF900 AND 0xFAFF
              OR unicode(substr(rest,1,1)) BETWEEN 0x20000 AND 0x2FA1F
              OR unicode(substr(rest,1,1)) BETWEEN 0x30000 AND 0x323AF)
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM seeds WHERE rest <> ''
  ),
  done AS (
    SELECT rowid, col, trim(acc) AS v FROM seeds WHERE rest = ''
  )
  SELECT rowid,
       max(CASE WHEN col = 'title' THEN v END),
       max(CASE WHEN col = 'artist' THEN v END),
       max(CASE WHEN col = 'album' THEN v END),
       max(CASE WHEN col = 'tags' THEN v END),
       max(CASE WHEN col = 'artists' THEN v END)
  FROM done GROUP BY rowid;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS songs_fts_ad AFTER DELETE ON songs BEGIN
  DELETE FROM songs_fts WHERE rowid = old.id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS songs_fts_au AFTER UPDATE OF title, artist, album ON songs BEGIN
  DELETE FROM songs_fts WHERE rowid = new.id;
  INSERT INTO songs_fts(rowid, title, artist, album, tags, artists)
  WITH RECURSIVE songs_src(id, title, artist, album) AS (SELECT new.id, new.title, new.artist, new.album),
  seeds(rowid, col, rest, acc) AS (
    SELECT id, 'title', ifnull(title,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artist', ifnull(artist,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'album', ifnull(album,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'tags', ifnull((SELECT group_concat(t.name, ' ') FROM song_tag_links l JOIN song_tags t ON t.id=l.tag_id WHERE l.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artists', ifnull((SELECT group_concat(a.name, ' ') FROM song_artists sa JOIN artists a ON a.id=sa.artist_id WHERE sa.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT rowid, col,
           substr(rest, 2),
           acc || CASE WHEN (unicode(substr(rest,1,1)) BETWEEN 0x3400 AND 0x9FFF
              OR unicode(substr(rest,1,1)) BETWEEN 0xF900 AND 0xFAFF
              OR unicode(substr(rest,1,1)) BETWEEN 0x20000 AND 0x2FA1F
              OR unicode(substr(rest,1,1)) BETWEEN 0x30000 AND 0x323AF)
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM seeds WHERE rest <> ''
  ),
  done AS (
    SELECT rowid, col, trim(acc) AS v FROM seeds WHERE rest = ''
  )
  SELECT rowid,
       max(CASE WHEN col = 'title' THEN v END),
       max(CASE WHEN col = 'artist' THEN v END),
       max(CASE WHEN col = 'album' THEN v END),
       max(CASE WHEN col = 'tags' THEN v END),
       max(CASE WHEN col = 'artists' THEN v END)
  FROM done GROUP BY rowid;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS songs_fts_tag_ai AFTER INSERT ON song_tag_links BEGIN
  DELETE FROM songs_fts WHERE rowid = new.song_id;
  INSERT INTO songs_fts(rowid, title, artist, album, tags, artists)
  WITH RECURSIVE songs_src(id, title, artist, album) AS (SELECT new.song_id, s.title, s.artist, s.album FROM songs s WHERE s.id = new.song_id),
  seeds(rowid, col, rest, acc) AS (
    SELECT id, 'title', ifnull(title,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artist', ifnull(artist,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'album', ifnull(album,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'tags', ifnull((SELECT group_concat(t.name, ' ') FROM song_tag_links l JOIN song_tags t ON t.id=l.tag_id WHERE l.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artists', ifnull((SELECT group_concat(a.name, ' ') FROM song_artists sa JOIN artists a ON a.id=sa.artist_id WHERE sa.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT rowid, col,
           substr(rest, 2),
           acc || CASE WHEN (unicode(substr(rest,1,1)) BETWEEN 0x3400 AND 0x9FFF
              OR unicode(substr(rest,1,1)) BETWEEN 0xF900 AND 0xFAFF
              OR unicode(substr(rest,1,1)) BETWEEN 0x20000 AND 0x2FA1F
              OR unicode(substr(rest,1,1)) BETWEEN 0x30000 AND 0x323AF)
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM seeds WHERE rest <> ''
  ),
  done AS (
    SELECT rowid, col, trim(acc) AS v FROM seeds WHERE rest = ''
  )
  SELECT rowid,
       max(CASE WHEN col = 'title' THEN v END),
       max(CASE WHEN col = 'artist' THEN v END),
       max(CASE WHEN col = 'album' THEN v END),
       max(CASE WHEN col = 'tags' THEN v END),
       max(CASE WHEN col = 'artists' THEN v END)
  FROM done GROUP BY rowid;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS songs_fts_tag_ad AFTER DELETE ON song_tag_links BEGIN
  DELETE FROM songs_fts WHERE rowid = old.song_id;
  INSERT INTO songs_fts(rowid, title, artist, album, tags, artists)
  WITH RECURSIVE songs_src(id, title, artist, album) AS (SELECT old.song_id, s.title, s.artist, s.album FROM songs s WHERE s.id = old.song_id),
  seeds(rowid, col, rest, acc) AS (
    SELECT id, 'title', ifnull(title,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artist', ifnull(artist,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'album', ifnull(album,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'tags', ifnull((SELECT group_concat(t.name, ' ') FROM song_tag_links l JOIN song_tags t ON t.id=l.tag_id WHERE l.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artists', ifnull((SELECT group_concat(a.name, ' ') FROM song_artists sa JOIN artists a ON a.id=sa.artist_id WHERE sa.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT rowid, col,
           substr(rest, 2),
           acc || CASE WHEN (unicode(substr(rest,1,1)) BETWEEN 0x3400 AND 0x9FFF
              OR unicode(substr(rest,1,1)) BETWEEN 0xF900 AND 0xFAFF
              OR unicode(substr(rest,1,1)) BETWEEN 0x20000 AND 0x2FA1F
              OR unicode(substr(rest,1,1)) BETWEEN 0x30000 AND 0x323AF)
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM seeds WHERE rest <> ''
  ),
  done AS (
    SELECT rowid, col, trim(acc) AS v FROM seeds WHERE rest = ''
  )
  SELECT rowid,
       max(CASE WHEN col = 'title' THEN v END),
       max(CASE WHEN col = 'artist' THEN v END),
       max(CASE WHEN col = 'album' THEN v END),
       max(CASE WHEN col = 'tags' THEN v END),
       max(CASE WHEN col = 'artists' THEN v END)
  FROM done GROUP BY rowid;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS songs_fts_artist_ai AFTER INSERT ON song_artists BEGIN
  DELETE FROM songs_fts WHERE rowid = new.song_id;
  INSERT INTO songs_fts(rowid, title, artist, album, tags, artists)
  WITH RECURSIVE songs_src(id, title, artist, album) AS (SELECT new.song_id, s.title, s.artist, s.album FROM songs s WHERE s.id = new.song_id),
  seeds(rowid, col, rest, acc) AS (
    SELECT id, 'title', ifnull(title,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artist', ifnull(artist,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'album', ifnull(album,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'tags', ifnull((SELECT group_concat(t.name, ' ') FROM song_tag_links l JOIN song_tags t ON t.id=l.tag_id WHERE l.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artists', ifnull((SELECT group_concat(a.name, ' ') FROM song_artists sa JOIN artists a ON a.id=sa.artist_id WHERE sa.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT rowid, col,
           substr(rest, 2),
           acc || CASE WHEN (unicode(substr(rest,1,1)) BETWEEN 0x3400 AND 0x9FFF
              OR unicode(substr(rest,1,1)) BETWEEN 0xF900 AND 0xFAFF
              OR unicode(substr(rest,1,1)) BETWEEN 0x20000 AND 0x2FA1F
              OR unicode(substr(rest,1,1)) BETWEEN 0x30000 AND 0x323AF)
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM seeds WHERE rest <> ''
  ),
  done AS (
    SELECT rowid, col, trim(acc) AS v FROM seeds WHERE rest = ''
  )
  SELECT rowid,
       max(CASE WHEN col = 'title' THEN v END),
       max(CASE WHEN col = 'artist' THEN v END),
       max(CASE WHEN col = 'album' THEN v END),
       max(CASE WHEN col = 'tags' THEN v END),
       max(CASE WHEN col = 'artists' THEN v END)
  FROM done GROUP BY rowid;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS songs_fts_artist_ad AFTER DELETE ON song_artists BEGIN
  DELETE FROM songs_fts WHERE rowid = old.song_id;
  INSERT INTO songs_fts(rowid, title, artist, album, tags, artists)
  WITH RECURSIVE songs_src(id, title, artist, album) AS (SELECT old.song_id, s.title, s.artist, s.album FROM songs s WHERE s.id = old.song_id),
  seeds(rowid, col, rest, acc) AS (
    SELECT id, 'title', ifnull(title,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artist', ifnull(artist,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'album', ifnull(album,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'tags', ifnull((SELECT group_concat(t.name, ' ') FROM song_tag_links l JOIN song_tags t ON t.id=l.tag_id WHERE l.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artists', ifnull((SELECT group_concat(a.name, ' ') FROM song_artists sa JOIN artists a ON a.id=sa.artist_id WHERE sa.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT rowid, col,
           substr(rest, 2),
           acc || CASE WHEN (unicode(substr(rest,1,1)) BETWEEN 0x3400 AND 0x9FFF
              OR unicode(substr(rest,1,1)) BETWEEN 0xF900 AND 0xFAFF
              OR unicode(substr(rest,1,1)) BETWEEN 0x20000 AND 0x2FA1F
              OR unicode(substr(rest,1,1)) BETWEEN 0x30000 AND 0x323AF)
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM seeds WHERE rest <> ''
  ),
  done AS (
    SELECT rowid, col, trim(acc) AS v FROM seeds WHERE rest = ''
  )
  SELECT rowid,
       max(CASE WHEN col = 'title' THEN v END),
       max(CASE WHEN col = 'artist' THEN v END),
       max(CASE WHEN col = 'album' THEN v END),
       max(CASE WHEN col = 'tags' THEN v END),
       max(CASE WHEN col = 'artists' THEN v END)
  FROM done GROUP BY rowid;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS songs_fts_tag_au AFTER UPDATE OF name ON song_tags BEGIN
  DELETE FROM songs_fts WHERE rowid IN (SELECT song_id FROM song_tag_links WHERE tag_id = old.id);
  INSERT INTO songs_fts(rowid, title, artist, album, tags, artists)
  WITH RECURSIVE songs_src(id, title, artist, album) AS (SELECT s.id, s.title, s.artist, s.album FROM songs s WHERE s.id IN (SELECT song_id FROM song_tag_links WHERE tag_id = old.id)),
  seeds(rowid, col, rest, acc) AS (
    SELECT id, 'title', ifnull(title,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artist', ifnull(artist,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'album', ifnull(album,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'tags', ifnull((SELECT group_concat(t.name, ' ') FROM song_tag_links l JOIN song_tags t ON t.id=l.tag_id WHERE l.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artists', ifnull((SELECT group_concat(a.name, ' ') FROM song_artists sa JOIN artists a ON a.id=sa.artist_id WHERE sa.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT rowid, col,
           substr(rest, 2),
           acc || CASE WHEN (unicode(substr(rest,1,1)) BETWEEN 0x3400 AND 0x9FFF
              OR unicode(substr(rest,1,1)) BETWEEN 0xF900 AND 0xFAFF
              OR unicode(substr(rest,1,1)) BETWEEN 0x20000 AND 0x2FA1F
              OR unicode(substr(rest,1,1)) BETWEEN 0x30000 AND 0x323AF)
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM seeds WHERE rest <> ''
  ),
  done AS (
    SELECT rowid, col, trim(acc) AS v FROM seeds WHERE rest = ''
  )
  SELECT rowid,
       max(CASE WHEN col = 'title' THEN v END),
       max(CASE WHEN col = 'artist' THEN v END),
       max(CASE WHEN col = 'album' THEN v END),
       max(CASE WHEN col = 'tags' THEN v END),
       max(CASE WHEN col = 'artists' THEN v END)
  FROM done GROUP BY rowid;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS songs_fts_artist_au AFTER UPDATE OF name ON artists BEGIN
  DELETE FROM songs_fts WHERE rowid IN (SELECT song_id FROM song_artists WHERE artist_id = old.id);
  INSERT INTO songs_fts(rowid, title, artist, album, tags, artists)
  WITH RECURSIVE songs_src(id, title, artist, album) AS (SELECT s.id, s.title, s.artist, s.album FROM songs s WHERE s.id IN (SELECT song_id FROM song_artists WHERE artist_id = old.id)),
  seeds(rowid, col, rest, acc) AS (
    SELECT id, 'title', ifnull(title,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artist', ifnull(artist,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'album', ifnull(album,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'tags', ifnull((SELECT group_concat(t.name, ' ') FROM song_tag_links l JOIN song_tags t ON t.id=l.tag_id WHERE l.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artists', ifnull((SELECT group_concat(a.name, ' ') FROM song_artists sa JOIN artists a ON a.id=sa.artist_id WHERE sa.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT rowid, col,
           substr(rest, 2),
           acc || CASE WHEN (unicode(substr(rest,1,1)) BETWEEN 0x3400 AND 0x9FFF
              OR unicode(substr(rest,1,1)) BETWEEN 0xF900 AND 0xFAFF
              OR unicode(substr(rest,1,1)) BETWEEN 0x20000 AND 0x2FA1F
              OR unicode(substr(rest,1,1)) BETWEEN 0x30000 AND 0x323AF)
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM seeds WHERE rest <> ''
  ),
  done AS (
    SELECT rowid, col, trim(acc) AS v FROM seeds WHERE rest = ''
  )
  SELECT rowid,
       max(CASE WHEN col = 'title' THEN v END),
       max(CASE WHEN col = 'artist' THEN v END),
       max(CASE WHEN col = 'album' THEN v END),
       max(CASE WHEN col = 'tags' THEN v END),
       max(CASE WHEN col = 'artists' THEN v END)
  FROM done GROUP BY rowid;
END;
-- +goose StatementEnd

-- 一次性回填存量数据（触发器只对迁移后的写入生效）。
-- +goose StatementBegin
  INSERT INTO songs_fts(rowid, title, artist, album, tags, artists)
  WITH RECURSIVE songs_src(id, title, artist, album) AS (SELECT id, title, artist, album FROM songs),
  seeds(rowid, col, rest, acc) AS (
    SELECT id, 'title', ifnull(title,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artist', ifnull(artist,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'album', ifnull(album,'') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'tags', ifnull((SELECT group_concat(t.name, ' ') FROM song_tag_links l JOIN song_tags t ON t.id=l.tag_id WHERE l.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT id, 'artists', ifnull((SELECT group_concat(a.name, ' ') FROM song_artists sa JOIN artists a ON a.id=sa.artist_id WHERE sa.song_id=songs_src.id), '') || ' ', '' FROM songs_src
    UNION ALL
    SELECT rowid, col,
           substr(rest, 2),
           acc || CASE WHEN (unicode(substr(rest,1,1)) BETWEEN 0x3400 AND 0x9FFF
              OR unicode(substr(rest,1,1)) BETWEEN 0xF900 AND 0xFAFF
              OR unicode(substr(rest,1,1)) BETWEEN 0x20000 AND 0x2FA1F
              OR unicode(substr(rest,1,1)) BETWEEN 0x30000 AND 0x323AF)
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM seeds WHERE rest <> ''
  ),
  done AS (
    SELECT rowid, col, trim(acc) AS v FROM seeds WHERE rest = ''
  )
  SELECT rowid,
       max(CASE WHEN col = 'title' THEN v END),
       max(CASE WHEN col = 'artist' THEN v END),
       max(CASE WHEN col = 'album' THEN v END),
       max(CASE WHEN col = 'tags' THEN v END),
       max(CASE WHEN col = 'artists' THEN v END)
  FROM done GROUP BY rowid;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TRIGGER IF EXISTS songs_fts_artist_au;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TRIGGER IF EXISTS songs_fts_tag_au;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TRIGGER IF EXISTS songs_fts_artist_ad;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TRIGGER IF EXISTS songs_fts_artist_ai;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TRIGGER IF EXISTS songs_fts_tag_ad;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TRIGGER IF EXISTS songs_fts_tag_ai;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TRIGGER IF EXISTS songs_fts_au;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TRIGGER IF EXISTS songs_fts_ad;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TRIGGER IF EXISTS songs_fts_ai;
-- +goose StatementEnd
-- +goose StatementBegin
DROP TABLE IF EXISTS songs_fts;
-- +goose StatementEnd
