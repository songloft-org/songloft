-- +goose Up
-- 歌曲全文搜索索引：FTS5 + 中文逐字切分。
--
-- 背景：原 keyword 搜索走 LIKE，只覆盖 title/artist/album/tag/artists 的连续子串，
-- 对中文分词（如「小黄花」命中「故事的小黄花」）无能为力，也不覆盖歌词。
-- 本迁移新增一张 FTS5 虚表，用 unicode61 分词；中文在写入时逐字加空格拆成独立
-- token，查询侧用同一规则切分后做短语匹配（见 internal/database/fulltext.go）。
--
-- 为什么不用 trigram：trigram 要求词长 >=3 字符，「晴天」「杰伦」这类 2 字中文
-- 全部漏检；逐字切分对任意长度中文都成立，且 unicode61 在两个 SQLite 驱动
-- （modernc 与 mattn/go-sqlite3）上均为内建，无需注册自定义函数。
--
-- 索引列与 songs 表同步由 AFTER INSERT/UPDATE/DELETE 触发器维护；本迁移一次性
-- 回填存量数据。songs_fts 为独立表（非 external content），因为它存的是切分后的
-- 文本而非原文。

-- +goose StatementBegin
-- 用普通 FTS5 表（非 contentless、非 external content）：UPDATE/DELETE 触发器需要
-- 按 rowid 删行，只有普通表支持。title/artist/album 都很短，副本开销可忽略。
CREATE VIRTUAL TABLE IF NOT EXISTS songs_fts USING fts5(
  title, artist, album,
  tokenize='unicode61'
);
-- +goose StatementEnd

-- 中文逐字拆分的规则（三列相同）：
--   把每个 CJK 统一表意文字（U+4E00..U+9FFF）前后各补一个空格，其余字符原样保留。
-- 用 SQLite 字符串比较实现「是否 CJK」，避开自定义函数依赖。

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS songs_fts_ai AFTER INSERT ON songs BEGIN
  INSERT INTO songs_fts(rowid, title, artist, album)
  WITH RECURSIVE s_title(rest, acc) AS (
    SELECT new.title || ' ', ''
    UNION ALL
    SELECT substr(rest, 2),
           acc || CASE WHEN substr(rest, 1, 1) >= '一' AND substr(rest, 1, 1) <= '鿿'
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM s_title WHERE rest <> ''
  ),
  s_artist(rest, acc) AS (
    SELECT new.artist || ' ', ''
    UNION ALL
    SELECT substr(rest, 2),
           acc || CASE WHEN substr(rest, 1, 1) >= '一' AND substr(rest, 1, 1) <= '鿿'
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM s_artist WHERE rest <> ''
  ),
  s_album(rest, acc) AS (
    SELECT new.album || ' ', ''
    UNION ALL
    SELECT substr(rest, 2),
           acc || CASE WHEN substr(rest, 1, 1) >= '一' AND substr(rest, 1, 1) <= '鿿'
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM s_album WHERE rest <> ''
  )
  SELECT new.id,
         trim((SELECT acc FROM s_title WHERE rest = '' LIMIT 1)),
         trim((SELECT acc FROM s_artist WHERE rest = '' LIMIT 1)),
         trim((SELECT acc FROM s_album  WHERE rest = '' LIMIT 1));
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS songs_fts_ad AFTER DELETE ON songs BEGIN
  DELETE FROM songs_fts WHERE rowid = old.id;
END;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE TRIGGER IF NOT EXISTS songs_fts_au AFTER UPDATE OF title, artist, album ON songs BEGIN
  DELETE FROM songs_fts WHERE rowid = old.id;
  INSERT INTO songs_fts(rowid, title, artist, album)
  WITH RECURSIVE s_title(rest, acc) AS (
    SELECT new.title || ' ', ''
    UNION ALL
    SELECT substr(rest, 2),
           acc || CASE WHEN substr(rest, 1, 1) >= '一' AND substr(rest, 1, 1) <= '鿿'
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM s_title WHERE rest <> ''
  ),
  s_artist(rest, acc) AS (
    SELECT new.artist || ' ', ''
    UNION ALL
    SELECT substr(rest, 2),
           acc || CASE WHEN substr(rest, 1, 1) >= '一' AND substr(rest, 1, 1) <= '鿿'
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM s_artist WHERE rest <> ''
  ),
  s_album(rest, acc) AS (
    SELECT new.album || ' ', ''
    UNION ALL
    SELECT substr(rest, 2),
           acc || CASE WHEN substr(rest, 1, 1) >= '一' AND substr(rest, 1, 1) <= '鿿'
                       THEN ' ' || substr(rest, 1, 1) || ' '
                       ELSE substr(rest, 1, 1) END
    FROM s_album WHERE rest <> ''
  )
  SELECT new.id,
         trim((SELECT acc FROM s_title WHERE rest = '' LIMIT 1)),
         trim((SELECT acc FROM s_artist WHERE rest = '' LIMIT 1)),
         trim((SELECT acc FROM s_album  WHERE rest = '' LIMIT 1));
END;
-- +goose StatementEnd

-- 一次性回填存量数据（触发器只对迁移后的写入生效）。
-- 递归 CTE 的递归项不能直接引用外部 FROM 表的列，因此把每首歌的三列先展开成
-- (rowid, col, 待切分文本) 三行作为 seed，统一递归切分后按 col 透视回三列。
-- +goose StatementBegin
INSERT INTO songs_fts(rowid, title, artist, album)
WITH RECURSIVE seeds(rowid, col, rest, acc) AS (
  SELECT id, 'title',  ifnull(title, '')  || ' ', '' FROM songs
  UNION ALL
  SELECT id, 'artist', ifnull(artist, '') || ' ', '' FROM songs
  UNION ALL
  SELECT id, 'album',  ifnull(album, '')  || ' ', '' FROM songs
  UNION ALL
  SELECT rowid, col,
         substr(rest, 2),
         acc || CASE WHEN substr(rest, 1, 1) >= '一' AND substr(rest, 1, 1) <= '鿿'
                     THEN ' ' || substr(rest, 1, 1) || ' '
                     ELSE substr(rest, 1, 1) END
  FROM seeds WHERE rest <> ''
),
done AS (
  SELECT rowid, col, trim(acc) AS v FROM seeds WHERE rest = ''
)
SELECT rowid,
       max(CASE WHEN col = 'title'  THEN v END),
       max(CASE WHEN col = 'artist' THEN v END),
       max(CASE WHEN col = 'album'  THEN v END)
FROM done GROUP BY rowid;
-- +goose StatementEnd

-- +goose Down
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
