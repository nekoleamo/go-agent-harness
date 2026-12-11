// session_search 的检索面测试(P4-4e:内嵌引擎)。
//
// 守的边界:
//  1. scope=workspace 默认按项目收窄,scope=all 不收窄;
//  2. truncated **恒为 false**(索引查询没有"扫到一半"这回事 —— 这条正是换引擎的理由);
//  3. 空查询 = 最近会话;meta.json 的显示名/概述仍补得上;
//  4. 库不存在时显式说明,不当"没有命中"。
package toolsessionsearch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/internal/memostore"
)

// fixture 建一个合成数据根:会话 jsonl + workspaces.json + meta.json,并导入记忆库。
type fixture struct {
	home, root, work string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	home := t.TempDir()
	f := &fixture{home: home, root: filepath.Join(home, "sessions"), work: filepath.Join(home, "work")}
	for _, d := range []string{f.root, f.work} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GAH_HOME", home)
	writeFile(t, filepath.Join(f.root, "workspaces.json"),
		fmt.Sprintf(`[{"key":"work","dir":%q,"ts":1},{"key":"other","dir":%q,"ts":1}]`, f.work, filepath.Join(home, "other")))
	return f
}

// addSession 写一个会话文件(主会话 = <key>.jsonl;子会话 = <key>.<id>.jsonl)并导入。
func (f *fixture) addSession(t *testing.T, name string, lines ...string) {
	t.Helper()
	p := filepath.Join(f.root, name)
	writeFile(t, p, strings.Join(lines, "\n")+"\n")
	f.importAll(t)
}

// importAll 增量导入(游标在库里,重复调用只补新内容)。
func (f *fixture) importAll(t *testing.T) {
	t.Helper()
	st, err := memostore.Open()
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	if err := st.EnsureSource(memostore.SourceID, f.root); err != nil {
		t.Fatal(err)
	}
	w := memostore.NewWriter(st, nil)
	if _, err := memostore.ImportSessions(st, w, f.root); err != nil {
		t.Fatalf("ImportSessions: %v", err)
	}
	w.Flush()
	_ = w.Close()
}

func (f *fixture) search(t *testing.T, q string, scope Scope) Result {
	t.Helper()
	res, err := Search(Options{Query: q, Workspace: f.work, Scope: scope})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if res.Truncated {
		t.Fatalf("truncated 必须恒为 false(索引查询没有扫一半): %+v", res.Notes)
	}
	return res
}

func TestWorkspaceScopeDefault(t *testing.T) {
	f := newFixture(t)
	f.addSession(t, "work.jsonl",
		ev("user/message", 1, "2026-01-01T10:00:00+08:00", userMsg("排查 goroutine 泄漏的现场")))
	f.addSession(t, "other.jsonl",
		ev("user/message", 1, "2026-01-01T10:05:00+08:00", userMsg("另一个项目也在排查 goroutine 泄漏")))

	res := f.search(t, "goroutine 泄漏", "")
	if len(res.Hits) != 1 || res.Hits[0].Key != "work" {
		t.Fatalf("默认应只搜当前工作区: %+v", res.Hits)
	}
	if res.Truncated {
		t.Fatal("truncated 应为 false")
	}
	all := f.search(t, "goroutine 泄漏", ScopeAll)
	if len(all.Hits) != 2 {
		t.Fatalf("scope=all 应跨项目: %+v", all.Hits)
	}
	// 命中带会话文件与项目目录(能据此切回去)
	if all.Hits[0].File == "" || all.Hits[0].Dir == "" {
		t.Fatalf("命中缺少文件/目录: %+v", all.Hits[0])
	}
}

func TestRecentModeAndMeta(t *testing.T) {
	f := newFixture(t)
	f.addSession(t, "work.jsonl",
		ev("user/message", 1, "2026-01-01T10:00:00+08:00", userMsg("修复内存泄漏")))
	writeFile(t, filepath.Join(f.root, "meta.json"),
		`{"work.jsonl":{"name":"内存泄漏排查","summary":{"text":"定位并修复了 goroutine 泄漏","topics":["gc"]}}}`)

	res := f.search(t, "", "")
	if res.Mode != "recent" {
		t.Fatalf("空查询应是 recent 模式: %s", res.Mode)
	}
	if len(res.Hits) == 0 {
		t.Fatal("最近会话应有内容")
	}
	h := res.Hits[0]
	if h.Name != "内存泄漏排查" || !strings.Contains(h.Summary, "goroutine 泄漏") || len(h.Topics) != 1 {
		t.Fatalf("meta.json 的显示名/概述没补上: %+v", h)
	}
	if h.Frames == 0 {
		t.Fatalf("frames(事件条数)应有值: %+v", h)
	}
}

func TestNoHitAndInvalidScope(t *testing.T) {
	f := newFixture(t)
	f.addSession(t, "work.jsonl",
		ev("user/message", 1, "2026-01-01T10:00:00+08:00", userMsg("完全无关的内容")))
	res := f.search(t, "zzzz-不存在的词", "")
	if len(res.Hits) != 0 || len(res.Notes) == 0 {
		t.Fatalf("没命中应显式说明: %+v", res)
	}
	if _, err := Search(Options{Query: "x", Scope: "planet"}); err == nil {
		t.Fatal("非法 scope 应报错")
	}
}

// TestMissingDBIsExplicit 库不存在:显式说明,不当"没有命中"。
func TestMissingDBIsExplicit(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GAH_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := Search(Options{Query: "任意"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Notes) == 0 || !strings.Contains(strings.Join(res.Notes, " "), "记忆库尚未建立") {
		t.Fatalf("缺库应显式说明: %+v", res.Notes)
	}
}

// TestLimitCap 返回条数上限 + 默认条数。
func TestLimitCap(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 30; i++ {
		f.addSession(t, fmt.Sprintf("work.%02d.jsonl", i),
			ev("user/message", 1, "2026-01-01T10:00:00+08:00", userMsg("同一个关键词 needle")))
	}
	res := f.search(t, "needle", "")
	if len(res.Hits) > defaultLimit {
		t.Fatalf("默认条数应封顶 %d,得到 %d", defaultLimit, len(res.Hits))
	}
	res2, err := Search(Options{Query: "needle", Workspace: f.work, Limit: 999})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Hits) > maxLimit {
		t.Fatalf("上限应封顶 %d,得到 %d", maxLimit, len(res2.Hits))
	}
}

// TestCostDecoupledFromLibrarySize 库变大不改变结果完整性(truncated 恒 false)。
func TestCostDecoupledFromLibrarySize(t *testing.T) {
	f := newFixture(t)
	f.addSession(t, "work.jsonl",
		ev("user/message", 1, "2026-01-01T10:00:00+08:00", userMsg("要查的这一条 delta 标记")))
	before := f.search(t, "delta", "")
	// 复制一个 200 行的"大"会话(旧实现对每个文件逐行扫,现在与命中的索引无关)
	big := make([]string, 0, 200)
	for i := 0; i < 200; i++ {
		big = append(big, ev("user/message", i+1, "2026-01-02T10:00:00+08:00",
			userMsg(fmt.Sprintf("无关的历史对话第 %d 条,内容很长但没有目标词", i))))
	}
	f.addSession(t, "other.20260102-1.jsonl", big...)
	after := f.search(t, "delta", "")
	if len(after.Hits) != len(before.Hits) || after.Truncated || before.Truncated {
		t.Fatalf("库变大不该影响完整性: before=%+v after=%+v", before.Hits, after.Hits)
	}
}

func TestToolNameAndSchemas(t *testing.T) {
	def := NewTool().Definition()
	if def.Name != ToolName || ToolName != "session_search" {
		t.Fatalf("工具名漂移: %s", def.Name)
	}
	if def.TimeoutMs != 20000 {
		t.Fatalf("必须声明超时: %d", def.TimeoutMs)
	}
	props, _ := def.InputSchema["properties"].(map[string]any)
	if _, ok := props["query"]; !ok {
		t.Fatal("schema 缺 query")
	}
	scope, _ := props["scope"].(map[string]any)
	vals, _ := scope["enum"].([]string)
	if len(vals) != 2 || vals[0] != "workspace" || vals[1] != "all" {
		t.Fatalf("scope 枚举漂移: %+v", vals)
	}
	req, _ := def.InputSchema["required"].([]any)
	if len(req) != 1 || req[0] != "query" {
		t.Fatalf("query 必填: %+v", req)
	}
	if len(def.PathParams) != 0 {
		t.Fatalf("不该声明路径参数: %+v", def.PathParams)
	}
	for _, want := range []string{"历史记录", "默认只搜当前工作区", "truncated", "不等于不存在"} {
		if !strings.Contains(def.Description, want) {
			t.Fatalf("工具描述缺口径 %q(模型据此判断结果可信度):\n%s", want, def.Description)
		}
	}
}

// —— 夹具小工具(与 host-session-log 的落盘形状一致:顶层 PascalCase)——

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// ev 造一行会话事件。
func ev(kind string, seq int, ts, payload string) string {
	return fmt.Sprintf(`{"Kind":%q,"Seq":%d,"Payload":%s,"TS":%q}`, kind, seq, payload, ts)
}

// userMsg 用户消息载荷。
func userMsg(text string) string {
	return fmt.Sprintf(`{"Content":%q}`, text)
}
