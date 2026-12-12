// 本文件:F1 读侧动作 —— 列举(file_list)/通配(file_glob)/内容搜索(file_grep)及辅助。

package toolfiles

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// entryKind 条目类型(目录判定按 lstat 所得的链接本身,避免符号链接指向目录被误当目录)。
func entryKind(d fs.DirEntry) string {
	switch {
	case d.IsDir():
		return "dir"
	case d.Type()&fs.ModeSymlink != 0:
		return "symlink"
	default:
		return "file"
	}
}

// statFields 大小/修改时间(取不到就省掉,不让一次 stat 失败毁掉整条结果)。
func statFields(d fs.DirEntry) (size int64, mod string) {
	info, err := d.Info()
	if err != nil {
		return 0, ""
	}
	return info.Size(), info.ModTime().Format(time.RFC3339)
}

// ── file_list ────────────────────────────────────────────────────

func (f *FilesTool) opList(ctx context.Context, tool string, a opsArgs) (any, error) {
	dir, err := f.resolve(ctx, orDot(a.Path), false)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	entries, err := os.ReadDir(dir) // 已按文件名排序 ⇒ 游标语义稳定
	if err != nil {
		return opFail("列目录", dir, err), nil
	}
	start, cerr := parseCursor(a.Cursor, len(entries))
	if cerr != nil {
		return map[string]any{"error": cerr.Error()}, nil
	}
	limit := parseLimit(a.Limit, listDefaultLimit, listMaxLimit)
	end := min(start+limit, len(entries))
	items := make([]any, 0, end-start)
	for _, d := range entries[start:end] {
		size, mod := statFields(d)
		it := map[string]any{
			"name": d.Name(), "type": entryKind(d), "path": filepath.Join(dir, d.Name()),
		}
		if d.Type().IsRegular() {
			it["size"] = size
		}
		if mod != "" {
			it["mod_time"] = mod
		}
		items = append(items, it)
	}
	res := map[string]any{"path": dir, "count": len(items), "entries": items}
	if end < len(entries) {
		res["next_cursor"] = strconv.Itoa(end)
		res["note"] = fmt.Sprintf("还有 %d 条未列出:传 cursor=%q 继续,或把 limit 调大(上限 %d)",
			len(entries)-end, strconv.Itoa(end), listMaxLimit)
	}
	return res, nil
}

func orDot(p string) string {
	if strings.TrimSpace(p) == "" {
		return "."
	}
	return p
}

// expandGlob 把常见 shell 风格写法展开成 path.Match 能用的候选集。
//
// 为什么必须有这一步:工具描述里推荐的 `**/*.go`,在 Go 的 `path.Match` 里**永远不中**
// (`*` 不跨 `/`,而 `**` 也不是它的特殊语法)。模型照着描述写,拿到的是空结果 ——
// 它会由此认为"这个目录里没有这类文件",而不是"我的写法不被支持"。
// 展开规则:原样 → 去掉 `**/` 前缀 → 把 `/**/` 换成 `/` → 去掉 `./` 前缀。
// 效果上 `**` 一律解释成"任意深度"(与 shell 的 globstar 同义);候选集里同时留着原样写法,
// 于是"恰好一层"的写法也不会被误伤。
func expandGlob(pattern string) []string {
	out := []string{pattern}
	q := pattern
	if strings.HasPrefix(q, "**/") {
		q = strings.TrimPrefix(q, "**/")
		out = append(out, q)
	}
	if strings.Contains(q, "/**/") {
		out = append(out, strings.ReplaceAll(q, "/**/", "/"))
	}
	if strings.HasPrefix(q, "./") {
		out = append(out, strings.TrimPrefix(q, "./"))
	}
	return out
}

// matchGlob 通配匹配:**相对路径**或**基名**任一命中即算命中。
//
// 基名这一条是为了 `*.go` 这种"我只要这类文件"的直觉写法(`a/b.go` 对 `*.go`
// 在 path.Match 下不命中,那是 Go 的语义而不是用户的意图)。
func matchGlob(pattern, rel, base string) bool {
	for _, p := range expandGlob(pattern) {
		if ok, err := path.Match(p, rel); err == nil && ok {
			return true
		}
		if ok, err := path.Match(p, base); err == nil && ok {
			return true
		}
	}
	return false
}

// ── file_glob ────────────────────────────────────────────────────

func (f *FilesTool) opGlob(ctx context.Context, tool string, a opsArgs) (any, error) {
	if strings.TrimSpace(a.Pattern) == "" {
		return opErr("file_glob: 需要 pattern(如 **/*.go)"), nil
	}
	if _, err := path.Match(a.Pattern, "probe"); err != nil {
		return opErr("file_glob: pattern 不是有效通配符 %q: %v", a.Pattern, err), nil
	}
	root, err := f.resolve(ctx, orDot(a.Path), false)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	limit := parseLimit(a.Limit, globDefaultLimit, globMaxLimit)
	matches := make([]string, 0, 16)
	truncated := false
	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// 不可读的子目录不该让整次搜索失败(手机/容器目录里太常见):跳过并继续。
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if matchGlob(a.Pattern, rel, d.Name()) {
			if len(matches) >= limit {
				truncated = true
				return filepath.SkipAll
			}
			matches = append(matches, p)
		}
		return nil
	})
	if walkErr != nil {
		return opFail("遍历", root, walkErr), nil
	}
	res := map[string]any{"root": root, "pattern": a.Pattern, "count": len(matches), "matches": matches}
	if truncated {
		res["truncated"] = true
		res["note"] = fmt.Sprintf("命中超过 %d 条,已截断:收窄 pattern 或分目录找", limit)
	}
	return res, nil
}

// ── file_grep ────────────────────────────────────────────────────

// isBinaryText 快速二进制判定(前 8 KiB 内出现 NUL 即判二进制;与 sdk.IsBinaryText 同思路,
// 这里自带一份是为了不把整文件读进内存)。
func isBinaryHead(b []byte) bool {
	if len(b) > 8000 {
		b = b[:8000]
	}
	for _, c := range b {
		if c == 0 {
			return true
		}
	}
	return false
}

// clipLine 单行截断到 grepMaxLine 个字符(按 rune 切,不切碎多字节字符)。
//
// 用 range 的字节下标切而不是 []rune 转换:后者会把整行再复制一份 —— 一行几 MB 的
// minified 文件只为了截到 500 字符而复制全文,不值得。
func clipLine(s string) (string, bool) {
	n := 0
	for j := range s {
		if n == grepMaxLine {
			return s[:j] + "…", true
		}
		n++
	}
	return s, false
}

func (f *FilesTool) opGrep(ctx context.Context, tool string, a opsArgs) (any, error) {
	if strings.TrimSpace(a.Pattern) == "" {
		return opErr("file_grep: 需要 pattern(Go 正则,如 func\\\\s+main)"), nil
	}
	expr := a.Pattern
	if a.IgnoreCase {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return opErr("file_grep: pattern 不是有效正则 %q: %v", a.Pattern, err), nil
	}
	if a.Glob != "" {
		if _, err := path.Match(a.Glob, "probe"); err != nil {
			return opErr("file_grep: glob 不是有效通配符 %q: %v", a.Glob, err), nil
		}
	}
	root, err := f.resolve(ctx, orDot(a.Path), false)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	limit := parseLimit(a.Limit, grepDefaultLimit, grepMaxLimit)
	type hit struct {
		Path string `json:"path"`
		Line int    `json:"line"`
		Text string `json:"text"`
	}
	hits := make([]hit, 0, 16)
	scanned, skipLarge, skipBinary, clipped, skipOther := 0, 0, 0, 0, 0
	truncated := false
	walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if len(hits) >= limit {
			truncated = true
			return filepath.SkipAll
		}
		if a.Glob != "" {
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return nil
			}
			if !matchGlob(a.Glob, filepath.ToSlash(rel), d.Name()) {
				return nil
			}
		}
		// 只处理**普通文件**:fifo/设备/socket 上的 ReadFile 同样会永久阻塞
		// (与复制 fifo 是同一族隐患)。符号链接按目标判定 —— 链接到普通文件照常搜。
		st, serr := os.Stat(p)
		if serr != nil || !st.Mode().IsRegular() {
			skipOther++
			return nil
		}
		if st.Size() > grepSkipFileSize {
			skipLarge++
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		if isBinaryHead(b) {
			skipBinary++
			return nil
		}
		scanned++
		for i, line := range strings.Split(string(b), "\n") {
			if len(hits) >= limit {
				truncated = true
				return filepath.SkipAll
			}
			line = strings.TrimSuffix(line, "\r")
			if !re.MatchString(line) {
				continue
			}
			text, wasClipped := clipLine(line)
			if wasClipped {
				clipped++
			}
			hits = append(hits, hit{Path: p, Line: i + 1, Text: text})
		}
		return nil
	})
	if walkErr != nil {
		return opFail("遍历", root, walkErr), nil
	}
	out := make([]any, 0, len(hits))
	for _, h := range hits {
		out = append(out, map[string]any{"path": h.Path, "line": h.Line, "text": h.Text})
	}
	res := map[string]any{
		"root": root, "pattern": a.Pattern, "count": len(out), "matches": out,
		"files_scanned": scanned, "skipped_large": skipLarge, "skipped_binary": skipBinary,
	}
	if skipOther > 0 {
		res["skipped_non_regular"] = skipOther // 特殊文件(如实报数,别让"搜过了"显得含糊)
	}
	if clipped > 0 {
		res["clipped_lines"] = clipped
		res["line_max_chars"] = grepMaxLine
	}
	if truncated {
		res["truncated"] = true
		res["note"] = fmt.Sprintf("命中超过 %d 条,已截断:收窄 pattern/glob,或提高 limit(上限 %d)", limit, grepMaxLimit)
	}
	return res, nil
}
