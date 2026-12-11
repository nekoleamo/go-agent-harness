// ingest.go:会话事件(jsonl 行)→ 记忆库事件行 的**唯一**映射,以及旧会话的首次导入。
//
// 为什么只有这一处映射:写时直通(新事件)与首启导入(旧 jsonl)看到的都是同一种行,
// 若各写一份"取哪些字段当文本"的逻辑,两边迟早不一致 —— 而那种不一致不会报错,
// 只会表现为"某个时间段的历史搜不到"。
//
// 只索引四类事件(用户说的最准,助手次之,工具是线索);其余(usage/summary/notice…)
// 不进索引:它们是过程或记账,不是"谁说过什么"。
package memostore

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nekoleamo/mnemo/mnemoapi"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// indexedKindJsonl 参与索引的事件类型:角色 + 载荷里承载文本的字段(线上 PascalCase)。
var indexedKindJsonl = map[string]struct {
	Role   string
	Fields []string
}{
	sdk.EventUserMessage:      {"user", []string{"Content"}},
	sdk.EventAssistantMessage: {"assistant", []string{"Content"}},
	sdk.EventToolCall:         {"tool", []string{"Name", "Arguments"}},
	sdk.EventToolResult:       {"tool", []string{"Name", "Content", "Error"}},
}

// jsonlEvent 会话文件里的一行(sdk.SessionEvent 的落盘形态)。
type jsonlEvent struct {
	Kind    string          `json:"Kind"`
	Seq     uint64          `json:"Seq"`
	Payload json.RawMessage `json:"Payload"`
	TS      time.Time       `json:"TS"`
}

// EventFromJSON 把一行会话事件转成记忆库事件行。ok=false 表示这类事件不进索引。
//
// sessionID 用**会话文件名**(不含 .jsonl):它既能唯一定位文件(session_search 的
// 输出要能让人切回去),也不依赖任何运行期 id。空行/坏行一律 ok=false,由调用方计数。
func EventFromJSON(sessionID string, line []byte) (mnemoapi.EventRow, bool) {
	line = []byte(strings.TrimSpace(string(line)))
	if len(line) == 0 {
		return mnemoapi.EventRow{}, false
	}
	var ev jsonlEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return mnemoapi.EventRow{}, false
	}
	ik, ok := indexedKindJsonl[ev.Kind]
	if !ok {
		return mnemoapi.EventRow{}, false
	}
	text, tool := payloadText(ev.Payload, ik.Fields)
	if strings.TrimSpace(text) == "" {
		return mnemoapi.EventRow{}, false
	}
	ts := ev.TS.UnixMilli()
	if ts <= 0 {
		ts = mnemoapi.NowMS()
	}
	return mnemoapi.EventRow{
		SessionID: sessionID,
		TurnIdx:   int(ev.Seq),
		TS:        ts,
		Role:      ik.Role,
		Kind:      ev.Kind,
		Text:      text,
		ToolName:  tool,
	}, true
}

// payloadText 从载荷里按字段清单取文本(顺序即重要性;工具名单独取出供筛选)。
func payloadText(payload json.RawMessage, fields []string) (text, tool string) {
	if len(payload) == 0 {
		return "", ""
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(payload, &m); err != nil {
		// 载荷是数组/字符串这类非对象形态:整体当文本(曾有纯字符串的 summary 载荷)。
		var s string
		if json.Unmarshal(payload, &s) == nil {
			return s, ""
		}
		return "", ""
	}
	var parts []string
	for _, f := range fields {
		raw, ok := m[f]
		if !ok || len(raw) == 0 {
			continue
		}
		if f == "Name" {
			var s string
			if json.Unmarshal(raw, &s) == nil && s != "" {
				tool = s
				parts = append(parts, s)
			}
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) == nil {
			parts = append(parts, s)
			continue
		}
		// 非字符串(结构化输出/参数对象):按 JSON 原文入索引,保证"搜得到"而不是丢。
		parts = append(parts, string(raw))
	}
	return strings.Join(parts, "\n"), tool
}

// SessionTitle 从首条用户消息派一个标题(给"最近会话"与命中行显示用)。
func SessionTitle(line []byte) string {
	ev, ok := EventFromJSON("", line)
	if !ok || ev.Role != "user" {
		return ""
	}
	t := strings.TrimSpace(strings.SplitN(ev.Text, "\n", 2)[0])
	r := []rune(t)
	if len(r) > 60 {
		t = string(r[:60]) + "…"
	}
	return t
}

// ImportResult 一次导入的统计(桌面端诊断与用例都用它)。
type ImportResult struct {
	Files   int   // 扫描到的会话文件数
	Events  int   // 入库事件数
	Skipped int   // 非索引类事件/坏行
	Bytes   int64 // 读入字节
}

// ImportSessions 把已有会话目录一次性导入记忆库(幂等:已导入的文件按字节游标跳过)。
//
// 游标的形态:mnemo 的 cursor 是**一个来源一个 JSON 串**(sources.cursor_json),不是 KV;
// 所以这里把「文件名 → 已读字节」整张表塞进那个串里,每次导入结束整体写回。
//
// 为什么按文件字节而不是"整目录标记已导入":会话文件是**追加**的 —— 上次导入后那次
// 会话又聊了 20 轮,再启动时应当只补新的尾巴,而不是重扫 18 MiB 或整段重写。
func ImportSessions(st *Store, w *Writer, root string) (ImportResult, error) {
	var res ImportResult
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return res, nil // 没有历史会话不是错误
		}
		return res, fmt.Errorf("列会话目录 %s: %w", root, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names) // 稳定顺序:同样的目录内容两次导入产生同样的库

	keys := WorkspaceKeys(root)
	cur := loadCursors(st)
	for _, name := range names {
		full := filepath.Join(root, name)
		res.Files++
		sid := strings.TrimSuffix(name, ".jsonl")
		n, skipped, read, off, err := importFile(w, sid, ProjectOfSession(sid, keys), full, cur[name])
		if err != nil {
			return res, err
		}
		cur[name] = off
		res.Events += n
		res.Skipped += skipped
		res.Bytes += read
	}
	if err := saveCursors(st, cur); err != nil {
		return res, err
	}
	return res, nil
}

// loadCursors 读游标表(坏 JSON 当空表:宁可多导一次,也不要因为一个字段卡死启动)。
func loadCursors(st *Store) map[string]int64 {
	raw, err := st.LoadCursor(SourceID)
	out := map[string]int64{}
	if err != nil || raw == "" || raw == "{}" {
		return out
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return map[string]int64{}
	}
	return out
}

func saveCursors(st *Store, cur map[string]int64) error {
	raw, err := json.Marshal(cur)
	if err != nil {
		return err
	}
	return st.SaveCursor(SourceID, string(raw))
}

// importFile 从 start 偏移把文件读到底,逐行入队;返回新的偏移(游标)。
func importFile(w *Writer, sid, project, path string, start int64) (events, skipped int, read int64, off int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, start, fmt.Errorf("开会话文件 %s: %w", path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return 0, 0, 0, start, err
	}
	if start > fi.Size() {
		start = 0 // 文件被截断/替换:从头再来(宁可重复一次,也不留空洞)
	}
	if start > 0 {
		if _, err := f.Seek(start, 0); err != nil {
			return 0, 0, 0, start, err
		}
	}
	var buf []byte
	chunk := make([]byte, 64<<10)
	off = start
	var title string
	for {
		n, rerr := f.Read(chunk)
		if n > 0 {
			read += int64(n)
			buf = append(buf, chunk[:n]...)
			for {
				i := indexByte(buf, '\n')
				if i < 0 {
					break
				}
				line := buf[:i]
				off += int64(i) + 1
				if row, ok := EventFromJSON(sid, line); ok {
					w.Append(row)
					events++
					if title == "" && row.Role == "user" {
						title = truncTitle(row.Text)
					}
				} else if len(strings.TrimSpace(string(line))) > 0 {
					skipped++
				}
				buf = buf[i+1:]
			}
		}
		if rerr != nil {
			break
		}
	}
	// 会话元信息:标题取首条用户消息;开始时间用文件 mtime(目录里没有更准的时钟,
	// 而它只需要撑起"最近会话"排序)。
	w.Session(mnemoapi.SessionRow{
		ID:        sid,
		SourceID:  SourceID,
		Harness:   "gah",
		Project:   project,
		Title:     title,
		StartedAt: fi.ModTime().UnixMilli(),
	})
	return events, skipped, read, off, nil
}

// indexByte 在字节切片里找分隔符(避免为此引 bytes 包做一次转换)。
func indexByte(b []byte, c byte) int {
	for i := range b {
		if b[i] == c {
			return i
		}
	}
	return -1
}

func truncTitle(s string) string {
	s = strings.TrimSpace(strings.SplitN(s, "\n", 2)[0])
	r := []rune(s)
	if len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}

// WorkspaceKeys 从会话目录的 workspaces.json 读已知项目 key(最长的优先,供归属判定)。
//
// 为什么不能靠"文件名里切一刀":会话文件有 `<key>.jsonl`(主)和 `<key>-<时间>-<n>.jsonl`
// (切换出来的会话)两种,而 key 自己就含 '-' —— 只有拿 workspaces.json 里的真 key
// 做最长前缀匹配才判得准(否则 `work-20260101-1` 会被当成一个新项目)。
func WorkspaceKeys(root string) []string {
	b, err := os.ReadFile(filepath.Join(root, "workspaces.json"))
	if err != nil {
		return nil
	}
	var recs []struct {
		Key string `json:"key"`
	}
	if json.Unmarshal(b, &recs) != nil {
		return nil
	}
	keys := make([]string, 0, len(recs))
	for _, r := range recs {
		if r.Key != "" {
			keys = append(keys, r.Key)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	return keys
}

// ProjectOfSession 会话文件名(不含 .jsonl)→ 项目 key。
//
// keys 为空(没有 workspaces.json)时退化成"取第一段":宁可归错项目,也不要让会话
// 在 scope=workspace 下彻底搜不到(那看起来像"这个会话从来没存在过")。
func ProjectOfSession(sid string, keys []string) string {
	// 自己保证"最长优先":调用方传进来的顺序不该影响归属判定(否则两个调用点迟早不一致)。
	if len(keys) > 1 {
		sorted := append([]string(nil), keys...)
		sort.Slice(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
		keys = sorted
	}
	for _, k := range keys {
		if sid == k || strings.HasPrefix(sid, k+"-") || strings.HasPrefix(sid, k+".") {
			return k
		}
	}
	if i := strings.IndexAny(sid, ".-"); i > 0 {
		return sid[:i]
	}
	return sid
}
