package database

import (
	"regexp"
	"strings"
)

// 本文件实现全文搜索的查询侧逻辑，与迁移 0052_songs_fulltext.sql 中的
// 「中文逐字切分」规则严格对应：把 CJK 统一表意文字前后补空格拆成独立 token，
// 其余字符（含英文、数字）原样保留。
//
// FTS 与原有 LIKE 以 OR 合并：LIKE 保持连续子串的老行为不变；FTS 新增的能力
// 是「空格分隔的多个词跨字段 AND」——例如「晴天 流行」分别在标题与标签里，
// 单个 LIKE 无法命中，FTS 把五个索引列的 token 合并后按 AND 取交集即可命中。
// 不要把「小黄花」命中「故事的小黄花」当作新增能力：那是连续子串，LIKE 本来
// 就能命中（作者的静态审查意见 2）。

var (
	// ftsQueryUnsafe 剔除 FTS5 MATCH 语法里有特殊含义的字符，以及一切标点。
	// 更保守的做法是「只保留字母/数字/CJK，其它一律当分隔符」，这样 ! , . 等
	// 不会残留成带标点的短语，纯标点输入会得到空串从而跳过 FTS（意见 5）。
	ftsQueryUnsafe = regexp.MustCompile(`[^\pL\pN\p{Mn}]+`)
)

// isCJK 判断是否 CJK 统一表意文字，与迁移 SQL 的码点区间判断一致（意见 6）：
//   - 基本区 + 扩展 A：U+3400..U+9FFF
//   - 兼容表意文字：U+F900..U+FAFF
//   - 扩展 B..F + 兼容补充：U+20000..U+2FA1F
//   - 扩展 G/H：U+30000..U+323AF
func isCJK(r rune) bool {
	return (r >= 0x3400 && r <= 0x9FFF) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0x20000 && r <= 0x2FA1F) ||
		(r >= 0x30000 && r <= 0x323AF)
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
//   - 只保留字母/数字/汉字，其它（含 FTS 语法字符和通用标点）当空格；
//   - 每个词单独切成一组 token，中文逐字、英文数字保持整词；
//   - 每组用双引号包成短语，组间 AND，保证「晴天 流行」这类跨字段组合命中；
//   - 没有任何可检索 token（如纯标点）返回空串，调用方跳过 FTS。
//
// 返回的表达式可直接绑定到 `WHERE songs_fts MATCH ?`。
func buildFTSQuery(keyword string) string {
	cleaned := strings.TrimSpace(ftsQueryUnsafe.ReplaceAllString(keyword, " "))
	if cleaned == "" {
		return ""
	}
	words := strings.Fields(cleaned)
	parts := make([]string, 0, len(words))
	for _, w := range words {
		tokens := strings.Fields(splitForFTS(w))
		if len(tokens) == 0 {
			continue
		}
		parts = append(parts, `"`+strings.Join(tokens, " ")+`"`)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " AND ")
}
