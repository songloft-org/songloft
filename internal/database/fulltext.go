package database

import (
	"regexp"
	"strings"
)

// 本文件实现全文搜索的查询侧逻辑，与迁移 0052_songs_fulltext.sql 中的
// 「中文逐字切分」规则严格对应：把 CJK 统一表意文字前后补空格拆成独立 token，
// 其余字符（含英文、数字）原样保留。
//
// FTS 与原有 LIKE 以 OR 合并：LIKE 保证连续子串的老行为不变，FTS 额外召回
// 分词命中的结果（如「小黄花」命中「故事的小黄花」）。两者都未命中才返回空。

var (
	// ftsPhraseUnsafe 匹配 FTS5 MATCH 语法里的特殊字符，查询前剔除，
	// 避免用户输入 " / * AND OR NOT ( ) 等触发语法错误或改变语义。
	ftsPhraseUnsafe = regexp.MustCompile(`["*^(){}:;\-]`)
)

// isCJK 判断是否 CJK 统一表意文字（U+4E00..U+9FFF），与迁移 SQL 的
// `>= '一' AND <= '鿿'` 字符串比较区间一致。
func isCJK(r rune) bool {
	return r >= 0x4E00 && r <= 0x9FFF
}

// splitForFTS 按迁移的同一规则切分文本：每个汉字前后补空格，其余原样。
// 返回值已 compress 过连续空格，可直接作为 FTS5 索引/查询内容。
func splitForFTS(s string) string {
	var b strings.Builder
	for _, r := range s {
		if isCJK(r) {
			b.WriteByte(' ')
			b.WriteRune(r)
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// buildFTSQuery 把用户关键词转成 FTS5 MATCH 短语表达式。
//
// 规则：
//   - 先切分中文、过滤 FTS 语法特殊字符；
//   - 短语用双引号包裹，要求 token 按序相邻（"晴 天" 命中 "晴  天"）；
//   - 多个词之间用 AND，保证「晴天 周杰伦」这类组合词全部命中；
//   - 若切分后没有任何可检索 token（如纯标点），返回空串表示跳过 FTS。
//
// 返回的表达式可直接绑定到 `WHERE songs_fts MATCH ?`。
func buildFTSQuery(keyword string) string {
	cleaned := ftsPhraseUnsafe.ReplaceAllString(keyword, " ")
	tokens := strings.Fields(splitForFTS(cleaned))
	if len(tokens) == 0 {
		return ""
	}
	// 每个原始词切成一组 token：中文逐字拆开，英文/数字保持整词
	// （与 SQL 触发器一致——触发器对非 CJK 字符原样保留，连续英文仍是单个 token）。
	// 短语用双引号包裹并要求 token 按序相邻，保证「晴天」不误命中「天晴」。
	words := strings.Fields(cleaned)
	parts := make([]string, 0, len(words))
	for _, w := range words {
		parts = append(parts, `"`+strings.Join(strings.Fields(splitForFTS(w)), " ")+`"`)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " AND ")
}
