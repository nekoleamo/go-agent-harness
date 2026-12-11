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
