// anchors.go:摘要的**四个锚点槽位**(P2-2b)。
//
// 为什么需要:摘要会被反复截断(每次折叠合并都截),而截断是按长度砍头尾 —— 于是最先丢的
// 往往正是"要干什么 / 还差什么 / 改的哪个文件 / 报的什么错"。这四类一旦丢了,模型只能
// 从残句里猜,而猜错比"缺一段历史"更贵(它会照错的继续做)。
//
// 口径(写死,不做可配置 —— 能配的东西没人配):
//   - 目标:最早那句任务陈述(用户原话),整段摘要只在最前面保留一次;
//   - 未决:含 待定/待确认/未决/TODO 的片段;
//   - 文件:看起来像路径的记号(必须带已知扩展名,免得把普通词当文件);
//   - 失败:error/失败/panic/traceback/exit code N 这类原文片段。
//
// 每个槽位最多 3 条、每条第 90 字符 —— 锚点是索引,不是正文;正文由摘要有多少预算决定。
package tokencompress

import (
	"regexp"
	"strings"
)

// anchorMark 摘要里锚点段的起始标记(mergeAnchors/splitAnchors 靠它往返)。
const anchorMark = "【锚点】"

var (
	anchorGoalRe = regexp.MustCompile(`(?:^|\n)(?:目标|任务|需求)[::]\s*([^\n]{1,90})`)
	anchorTodoRe = regexp.MustCompile(`[^\n]{0,60}(?:待定|待确认|未决|TODO|待办)[^\n]{0,40}`)
	anchorFileRe = regexp.MustCompile(`[A-Za-z0-9_./@-]+\.(?:go|ts|js|vue|md|ya?ml|json|py|rs|java|kt|sh|sql|toml|csv|xlsx|docx|txt)`)
	anchorFailRe = regexp.MustCompile(`(?i)[^\n]{0,40}(?:error|错误|失败|panic|traceback|exit code \d+|failed)[^\n]{0,60}`)
)

// anchorSet 四个槽位。
type anchorSet struct {
	Goal                string
	Todos, Files, Fails []string
}

// anchorsOf 从一段文本里抽锚点(用于新折进来的那段与已有摘要)。
func anchorsOf(text string) anchorSet {
	var a anchorSet
	if text == "" {
		return a
	}
	if m := anchorGoalRe.FindStringSubmatch(text); len(m) == 2 {
		a.Goal = strings.TrimSpace(m[1])
	}
	a.Todos = collectMatches(anchorTodoRe, text, 3)
	a.Files = collectMatches(anchorFileRe, text, 3)
	a.Fails = collectMatches(anchorFailRe, text, 3)
	return a
}

// collectMatches 逐条抽取 + 去重 + 限条数(每条再裁长度 —— 锚点是索引,不是正文)。
func collectMatches(re *regexp.Regexp, text string, max int) []string {
	if max <= 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, m := range re.FindAllString(text, -1) {
		m = strings.TrimSpace(m)
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, clip(m, 90))
		if len(out) >= max {
			break
		}
	}
	return out
}

// mergeAnchors 合并新旧锚点:目标以**最新出现的**为准(任务陈述被改写时以新为准),
// 其余追加去重(老的在先 —— 它们是更早的背景)。
func mergeAnchors(old, add anchorSet) anchorSet {
	out := anchorSet{Goal: old.Goal}
	if add.Goal != "" {
		out.Goal = add.Goal
	}
	out.Todos = appendUnique(old.Todos, add.Todos, 3)
	out.Files = appendUnique(old.Files, add.Files, 3)
	out.Fails = appendUnique(old.Fails, add.Fails, 3)
	return out
}

func appendUnique(a, b []string, max int) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range append(append([]string{}, a...), b...) {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
		if len(out) >= max {
			break
		}
	}
	return out
}

// renderAnchors 锚点 → 一段固定前缀(空锚点集返回空串,不留空段)。
func renderAnchors(a anchorSet) string {
	var parts []string
	if a.Goal != "" {
		parts = append(parts, "目标:"+a.Goal)
	}
	if len(a.Todos) > 0 {
		parts = append(parts, "未决:"+strings.Join(a.Todos, " | "))
	}
	if len(a.Files) > 0 {
		parts = append(parts, "文件:"+strings.Join(a.Files, " | "))
	}
	if len(a.Fails) > 0 {
		parts = append(parts, "失败:"+strings.Join(a.Fails, " | "))
	}
	if len(parts) == 0 {
		return ""
	}
	return anchorMark + strings.Join(parts, "; ")
}

// splitAnchors 把摘要拆成 (锚点集, 去掉锚点段后的正文) —— 幂等:没有锚点段就原样返回。
func splitAnchors(summary string) (anchorSet, string) {
	i := strings.Index(summary, anchorMark)
	if i < 0 {
		return anchorSet{}, summary
	}
	head := summary[:i]
	rest := summary[i+len(anchorMark):]
	// 锚点段到第一个换行(或整段)结束;正文从那里接上。
	end := strings.IndexByte(rest, '\n')
	line := rest
	body := ""
	if end >= 0 {
		line = rest[:end]
		body = rest[end+1:]
	}
	return parseAnchorLine(line), head + body
}

// parseAnchorLine 解析 "目标:…; 未决:…; 文件:…; 失败:…"。
func parseAnchorLine(line string) anchorSet {
	var a anchorSet
	for _, part := range strings.Split(line, ";") {
		part = strings.TrimSpace(part)
		name, val, ok := strings.Cut(part, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(name) {
		case "目标":
			a.Goal = strings.TrimSpace(val)
		case "未决":
			a.Todos = splitItems(val)
		case "文件":
			a.Files = splitItems(val)
		case "失败":
			a.Fails = splitItems(val)
		}
	}
	return a
}

func splitItems(v string) []string {
	var out []string
	for _, s := range strings.Split(v, "|") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// stripAnchorSpans 从正文里去掉已被抽成锚点的片段(避免同一件事在摘要里出现两遍)。
func stripAnchorSpans(text string) string {
	for _, re := range []*regexp.Regexp{anchorGoalRe, anchorTodoRe, anchorFailRe, anchorFileRe} {
		text = re.ReplaceAllString(text, " ")
	}
	return text
}

// renderAnchorsLimited 在 max 个字符内渲染锚点,**按槽位缩短而不是整段裁尾** ——
// 整段裁尾会把"文件/失败"这两个排在后面的槽位直接砍掉,而那正是最不能丢的两类。
func renderAnchorsLimited(a anchorSet, max int) string {
	if max <= 0 {
		return ""
	}
	if r := renderAnchors(a); len([]rune(r)) <= max {
		return r
	}
	for _, cap := range []int{60, 40, 24, 12} {
		if r := renderAnchors(shrinkAnchors(a, cap)); len([]rune(r)) <= max {
			return r
		}
	}
	return clip(renderAnchors(shrinkAnchors(a, 8)), max)
}

// shrinkAnchors 把每个条目的显示长度收到 max(槽位本身保留)。
func shrinkAnchors(a anchorSet, max int) anchorSet {
	out := anchorSet{Goal: clip(a.Goal, max)}
	for _, s := range a.Todos {
		out.Todos = append(out.Todos, clip(s, max))
	}
	for _, s := range a.Files {
		out.Files = append(out.Files, clip(s, max))
	}
	for _, s := range a.Fails {
		out.Fails = append(out.Fails, clip(s, max))
	}
	return out
}
