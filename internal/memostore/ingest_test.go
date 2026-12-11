// 映射与导入的用例:同一条线上的一次写、一次导入,必须落成同一种事件行。
package memostore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nekoleamo/mnemo/mnemoapi"
)

// 一行真实形态的会话事件(与 host-session-log 落盘一致)。
const userLine = `{"Kind":"user/message","Seq":1,"Payload":{"Content":"为什么 sandbox 校验不生效"},"TS":"2026-12-11T10:00:00Z"}`
const asstLine = `{"Kind":"assistant/message","Seq":2,"Payload":{"Content":"因为宿主没装配 ctx.sandbox"},"TS":"2026-12-11T10:00:01Z"}`
const toolCallLine = `{"Kind":"tool/call","Seq":3,"Payload":{"Name":"read","Arguments":"{\"path\":\"a.go\"}"},"TS":"2026-12-11T10:00:02Z"}`
const usageLine = `{"Kind":"session/usage","Seq":4,"Payload":{"PromptTokens":10},"TS":"2026-12-11T10:00:03Z"}`

func TestEventFromJSONKinds(t *testing.T) {
	cases := []struct {
		name     string
		line     string
		ok       bool
		role     string
		contains string
		tool     string
	}{
		{"用户消息", userLine, true, "user", "sandbox 校验", ""},
		{"助手消息", asstLine, true, "assistant", "ctx.sandbox", ""},
		{"工具调用", toolCallLine, true, "tool", "a.go", "read"},
		{"记账事件不入索引", usageLine, false, "", "", ""},
		{"空行", "  ", false, "", "", ""},
		{"坏行", `{"Kind":`, false, "", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			row, ok := EventFromJSON("proj.s1", []byte(c.line))
			if ok != c.ok {
				t.Fatalf("ok=%v want %v", ok, c.ok)
			}
			if !ok {
				return
			}
			if row.Role != c.role || row.SessionID != "proj.s1" {
				t.Fatalf("role/session 不对: %+v", row)
			}
			if !strings.Contains(row.Text, c.contains) {
				t.Fatalf("文本应含 %q: %q", c.contains, row.Text)
			}
			if row.ToolName != c.tool {
				t.Fatalf("工具名=%q want %q", row.ToolName, c.tool)
			}
			if row.TS <= 0 || row.TurnIdx == 0 {
				t.Fatalf("时间/序号未回填: %+v", row)
			}
		})
	}
}

// TestImportSessions 首启导入:写库后能召回,二次导入不重复(游标),追加内容才补进来。
func TestImportSessions(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	root := filepath.Join(t.TempDir(), "sessions")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "proj.jsonl")
	if err := os.WriteFile(file, []byte(userLine+"\n"+asstLine+"\n"+usageLine+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.EnsureSource(SourceID, root); err != nil {
		t.Fatal(err)
	}
	w := NewWriter(st, nil)
	res, err := ImportSessions(st, w, root)
	if err != nil {
		t.Fatalf("ImportSessions: %v", err)
	}
	w.Flush()
	if res.Files != 1 || res.Events != 2 || res.Skipped != 1 {
		t.Fatalf("导入统计不对: %+v", res)
	}
	hits, err := st.Recall(context.Background(), "sandbox 校验", 5)
	if err != nil || len(hits) == 0 {
		t.Fatalf("导入后应能召回: hits=%d err=%v", len(hits), err)
	}
	if hits[0].SessionID != "proj" {
		t.Fatalf("会话 id 应为文件名去掉 .jsonl: %q", hits[0].SessionID)
	}

	// 二次导入:同一份内容不重复入库(按字节游标跳过)
	before := countRows(t, st, "events")
	res2, err := ImportSessions(st, w, root)
	if err != nil {
		t.Fatal(err)
	}
	w.Flush()
	if after := countRows(t, st, "events"); after != before {
		t.Fatalf("重复导入不该新增事件: %d → %d (res=%+v)", before, after, res2)
	}

	// 追加新尾巴:只补增量
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(fmt.Sprintf(`{"Kind":"user/message","Seq":9,"Payload":{"Content":"追加的一条 zeta"},"TS":"2026-12-11T11:00:00Z"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	res3, err := ImportSessions(st, w, root)
	if err != nil {
		t.Fatal(err)
	}
	w.Flush()
	if res3.Events != 1 {
		t.Fatalf("应只补 1 条增量,得到 %+v", res3)
	}
	if hits, _ := st.Recall(context.Background(), "zeta", 5); len(hits) == 0 {
		t.Fatal("增量未入库")
	}
}

func countRows(t *testing.T, st *Store, table string) int {
	t.Helper()
	var n int
	if err := st.db.R().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func TestProjectOfSession(t *testing.T) {
	keys := []string{"work", "work-2"} // 最长优先由 WorkspaceKeys 保证
	cases := []struct{ in, want string }{
		{"work", "work"},
		{"work.20260101-1", "work"},
		{"work-20260101-1", "work"},     // 切换会话:key-时间-序号
		{"work-2-20260102-3", "work-2"}, // 长 key 必须赢
		{"stranger", "stranger"},        // 未知项目:退回整段
	}
	for _, c := range cases {
		if got := ProjectOfSession(c.in, keys); got != c.want {
			t.Fatalf("ProjectOfSession(%q)=%q want %q", c.in, got, c.want)
		}
	}
	if got := ProjectOfSession("anything", nil); got != "anything" {
		t.Fatalf("没有 workspaces.json 时应退回整段: %q", got)
	}
}

func TestSessionTitle(t *testing.T) {
	if got := SessionTitle([]byte(userLine)); !strings.Contains(got, "sandbox") {
		t.Fatalf("标题应取首条用户消息: %q", got)
	}
	if got := SessionTitle([]byte(asstLine)); got != "" {
		t.Fatalf("非用户消息不该产生标题: %q", got)
	}
}

// 保持 mnemoapi 引用(否则该包在此测试里未被用到时会报编译错)。
var _ = mnemoapi.NowMS
