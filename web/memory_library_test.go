// 会话检索库端点的行为(桌面端四入口的后端)。
package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/internal/memostore"
)

func libraryServer(t *testing.T) (*Server, *httptest.ResponseRecorder) {
	t.Helper()
	t.Setenv("GAH_HOME", t.TempDir())
	return &Server{}, httptest.NewRecorder()
}

// TestMemoryLibraryGet 库不存在:回空视图(**不是** 500,也不是 404 —— 面板据此显示"未建立")。
func TestMemoryLibraryGet(t *testing.T) {
	s, w := libraryServer(t)
	s.handleMemoryLibrary(w, httptest.NewRequest(http.MethodGet, "/api/memory/library", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("空库应 200: %d %s", w.Code, w.Body.String())
	}
	var v memoryLibraryView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("响应应是合法 JSON: %v", err)
	}
	if v.Exists {
		t.Fatal("新根下不该已存在库")
	}
	if v.RetDays != memostore.DefaultRetentionDays {
		t.Fatalf("应带上默认保留期: %d", v.RetDays)
	}
	if v.Items == nil {
		t.Fatal("history 应是空数组而不是 null(前端不为两种空态写分支)")
	}
}

// TestMemoryLibraryImportThenPrune 导入 → 浏览 → 清理 三步走通,回执与命令面同口径。
func TestMemoryLibraryImportThenPrune(t *testing.T) {
	s, w := libraryServer(t)
	dir := t.TempDir()
	sync := filepath.Join(dir, "sync.ndjson")
	if err := os.WriteFile(sync, []byte(
		`{"kind":"note","note":{"project":"p","kind":"decision","state":"accepted","text":"交付前先跑测试","created_at":1,"updated_at":2}}`+"\n"+
			`{"kind":"fact","fact":{"project":"p","subject":"build","claim":"构建走 sandbox","state":"active"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"action": "import", "path": sync})
	s.handleMemoryLibrary(w, httptest.NewRequest(http.MethodPost, "/api/memory/library", strings.NewReader(string(body))))
	if w.Code != http.StatusOK {
		t.Fatalf("导入应成功: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"notes":1`) {
		t.Fatalf("回执应报增量: %s", w.Body.String())
	}

	// 浏览:能看到导入的历史语料(带来源标记)
	w2 := httptest.NewRecorder()
	s.handleMemoryLibrary(w2, httptest.NewRequest(http.MethodGet, "/api/memory/library", nil))
	var v memoryLibraryView
	if err := json.Unmarshal(w2.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if !v.Exists || v.SizeB <= 0 || v.Notes != 1 || v.Facts != 1 {
		t.Fatalf("浏览视图不对: %+v", v)
	}
	if len(v.Items) != 1 || v.Items[0].Source != memostore.SourceHistory {
		t.Fatalf("历史语料应带来源标记: %+v", v.Items)
	}

	// 清理:没有更早会话 → 无需清理(不是错误)
	w3 := httptest.NewRecorder()
	body3, _ := json.Marshal(map[string]any{"action": "prune", "days": 180})
	s.handleMemoryLibrary(w3, httptest.NewRequest(http.MethodPost, "/api/memory/library", strings.NewReader(string(body3))))
	if w3.Code != http.StatusOK || !strings.Contains(w3.Body.String(), "无需清理") {
		t.Fatalf("空清理应 200 + 无需清理: %d %s", w3.Code, w3.Body.String())
	}
}

// TestMemoryLibraryBadRequests 参数问题一律 400,且消息可读(面板直接显示)。
func TestMemoryLibraryBadRequests(t *testing.T) {
	s, w := libraryServer(t)
	cases := []struct{ body, want string }{
		{`{"action":"import"}`, "缺少 path"},
		{`{"action":"import","path":"/不存在/x.ndjson"}`, "打不开文件"},
		{`{"action":"whatever"}`, "未知动作"},
		{`not-json`, "坏请求体"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		s.handleMemoryLibrary(rec, httptest.NewRequest(http.MethodPost, "/api/memory/library", strings.NewReader(c.body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%q 应 400,得到 %d", c.body, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), c.want) {
			t.Fatalf("%q 的消息应含 %q,得到 %s", c.body, c.want, rec.Body.String())
		}
	}
	_ = w
}

// TestMemoryLibraryExport 导出动作:用户给路径就写到那儿,不给就落默认落点;
// 写不进去是 400(路径问题),不是 500。
func TestMemoryLibraryExport(t *testing.T) {
	s, _ := libraryServer(t)
	// 结论层先放一条(导出物里要能看到它)
	// 默认路径导出
	rec := httptest.NewRecorder()
	body, _ := json.Marshal(map[string]any{"action": "export"})
	s.handleMemoryLibrary(rec, httptest.NewRequest(http.MethodPost, "/api/memory/library", strings.NewReader(string(body))))
	if rec.Code != http.StatusOK {
		t.Fatalf("默认路径导出应成功: %d %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	p, _ := out["path"].(string)
	if !strings.HasSuffix(p, ".md") || !strings.Contains(p, "exports") {
		t.Fatalf("默认落点应在数据根的 exports/ 下: %q", p)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("导出文件应存在: %v", err)
	}
	// 用户指定路径
	dir := t.TempDir()
	want := filepath.Join(dir, "mine.md")
	body2, _ := json.Marshal(map[string]any{"action": "export", "path": want})
	rec2 := httptest.NewRecorder()
	s.handleMemoryLibrary(rec2, httptest.NewRequest(http.MethodPost, "/api/memory/library", strings.NewReader(string(body2))))
	var out2 map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &out2); err != nil {
		t.Fatalf("响应不是 JSON: %v %s", err, rec2.Body.String())
	}
	// 按**字段**比路径:在 JSON 文本里 Contains 原始路径,Windows 上反斜杠是双写的 ⇒ 恒假
	// (2026-12-13 发布 CI 实测)。
	if rec2.Code != http.StatusOK || out2["path"] != want {
		t.Fatalf("指定路径导出应成功并回显路径: %d %v", rec2.Code, out2["path"])
	}
	if _, err := os.Stat(want); err != nil {
		t.Fatalf("指定路径的文件应存在: %v", err)
	}
	// 坏路径(父级是个文件)⇒ 400
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	body3, _ := json.Marshal(map[string]any{"action": "export", "path": filepath.Join(blocker, "x.md")})
	rec3 := httptest.NewRecorder()
	s.handleMemoryLibrary(rec3, httptest.NewRequest(http.MethodPost, "/api/memory/library", strings.NewReader(string(body3))))
	if rec3.Code != http.StatusBadRequest {
		t.Fatalf("路径不可写应 400: %d %s", rec3.Code, rec3.Body.String())
	}
}
