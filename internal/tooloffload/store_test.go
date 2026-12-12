// store_test.go:原文缓存(P2-2a)的三条口径 —— 内容寻址可取回、有界(上限/保留期)、不静默。
package tooloffload

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

func newStore(t *testing.T) Store {
	t.Helper()
	t.Setenv("GAH_HOME", t.TempDir())
	return Store{}
}

// TestSaveLoadRoundTrip 取回的原文与写入的**逐字节一致**,id 是 sha256 且幂等。
func TestSaveLoadRoundTrip(t *testing.T) {
	s := newStore(t)
	text := "第一行\n第二行\t制表符\n" + strings.Repeat("长内容🙂", 100)
	id, err := s.Save(text)
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != 64 {
		t.Fatalf("id 应是 sha256 十六进制,got %q", id)
	}
	back, err := s.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if back != text {
		t.Fatal("取回的原文与写入的不一致")
	}
	// 内容寻址:同一份内容再存一次是同一个 id(重试安全、零重复占用)
	id2, err := s.Save(text)
	if err != nil || id2 != id {
		t.Fatalf("同一内容应得同一 id: %q vs %q (%v)", id2, id, err)
	}
	// 落在 $GAH_HOME 下(便携纪律)
	if _, err := os.Stat(filepath.Join(sdk.Home(), "cache", "offload", id+".txt")); err != nil {
		t.Fatalf("应落在数据根的 cache/offload 下: %v", err)
	}
}

// TestPageConcatenationIsExact 逐段取回拼起来 == 原文(UTF-8 多字节字符不许被切开)。
func TestPageConcatenationIsExact(t *testing.T) {
	s := newStore(t)
	text := strings.Repeat("甲乙丙abc🙂\n", 300)
	id, err := s.Save(text)
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	off := 0
	for i := 0; i < 100; i++ {
		p, err := s.Page(id, off, 777)
		if err != nil {
			t.Fatal(err)
		}
		sb.WriteString(p.Content)
		if !p.More {
			break
		}
		off = p.NextOffset
	}
	if got := sb.String(); got != text {
		t.Fatalf("分页拼接与原文不一致(len %d vs %d)", len(got), len(text))
	}
	// 越界 offset = 到底(空页),不是错误
	p, err := s.Page(id, 1<<20, 100)
	if err != nil || p.Content != "" || p.More {
		t.Fatalf("越界应得空页:%+v %v", p, err)
	}
}

// TestTooLargeNotSaved 超单文件上限:不落盘 + 显式 ErrTooLarge(不写一半、不静默跳过)。
func TestTooLargeNotSaved(t *testing.T) {
	s := newStore(t)
	s.MaxBytes = 1024
	if _, err := s.Save(strings.Repeat("x", 2048)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("应报 ErrTooLarge, got %v", err)
	}
	if got := s.List(); len(got) != 0 {
		t.Fatalf("超上限不该留下文件: %v", got)
	}
}

// TestPurgeExpired 超保留期自动清;未超期的留着。
func TestPurgeExpired(t *testing.T) {
	s := newStore(t)
	old, err := s.Save("旧的")
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := s.Save("新的")
	if err != nil {
		t.Fatal(err)
	}
	// 把"旧的"的 mtime 拨回 30 天前(内容寻址,不能靠改内容区分)
	oldPath := filepath.Join(s.dir(), old+".txt")
	past := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(oldPath, past, past); err != nil {
		t.Fatal(err)
	}
	n, err := s.Purge()
	if err != nil || n != 1 {
		t.Fatalf("应清掉 1 个超期条目,got %d (%v)", n, err)
	}
	if _, err := s.Load(old); err == nil {
		t.Fatal("超期条目应已删除")
	}
	if _, err := s.Load(fresh); err != nil {
		t.Fatalf("未超期条目不该被删: %v", err)
	}
}

// TestSaveHitRefreshesBeforePurge 命中一条**已超期**的缓存时要先刷新 mtime 再清理,
// 否则 purgeLocked 会先删掉它、Chtimes 静默失败,而 Save 照样返回 id。
// 回归现场(2026-12-12 审查):把 mtime 拨到保留期之外再存同一内容,
// Save 返回 err=nil,但文件已不在,Load 报「取不到缓存原文」。
func TestSaveHitRefreshesBeforePurge(t *testing.T) {
	s := newStore(t)
	text := "同一份内容,只靠 mtime 区分新旧"
	id, err := s.Save(text)
	if err != nil {
		t.Fatal(err)
	}
	// 内容寻址:改不了内容,只能把 mtime 拨回保留期之外,模拟"很久以前存过"
	p := filepath.Join(s.dir(), id+".txt")
	stale := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(p, stale, stale); err != nil {
		t.Fatal(err)
	}
	id2, err := s.Save(text)
	if err != nil || id2 != id {
		t.Fatalf("命中已超期条目应成功返回同一 id:%q (%v)", id2, err)
	}
	if back, err := s.Load(id); err != nil || back != text {
		t.Fatalf("命中后条目必须仍可取回:%v", err)
	}
	// 刚刷新过的条目不该被紧接着的清理带走
	if n, err := s.Purge(); err != nil || n != 0 {
		t.Fatalf("刚刷新的条目不该被清理,got %d (%v)", n, err)
	}
}

// TestLoadRejectsBadID id 会进 filepath.Join:非十六进制形态一律拒绝(路径穿越)。
func TestLoadRejectsBadID(t *testing.T) {
	s := newStore(t)
	for _, bad := range []string{"", "../etc/passwd", "abc", strings.Repeat("g", 64), "/abs"} {
		if _, err := s.Load(bad); err == nil {
			t.Fatalf("%q 应被拒绝", bad)
		}
	}
}

// TestAnnotate 注记:JSON 形态写进 _offloaded,信封形态追加一行;都带 offload_id 与取回方式。
func TestAnnotate(t *testing.T) {
	id := strings.Repeat("a", 64)
	js := `{"output":"…省略…","_offloaded":{"orig_chars":9}}`
	out := Annotate(js, id)
	if !strings.Contains(out, "offload_id") || !strings.Contains(out, "tool_result_page") {
		t.Fatalf("JSON 注记缺 id 或取回方式:%s", out)
	}
	plain := "头…[省略 10 字符]…尾"
	out2 := Annotate(plain, id)
	if !strings.Contains(out2, id) || !strings.Contains(out2, "tool_result_page") {
		t.Fatalf("信封注记缺 id 或取回方式:%s", out2)
	}
	if MarkUncached(plain, "太大了") == plain {
		t.Fatal("MarkUncached 应留下可见说明(不假装能取回)")
	}
}

// TestListOrderAndFilter List 只列缓存条目并按 mtime 升序;临时文件/杂物不进清单。
func TestListOrderAndFilter(t *testing.T) {
	s := newStore(t)
	a, _ := s.Save("先写的")
	b, _ := s.Save("后写的")
	dir := s.dir()
	// 把 a 拨早一小时,验证按 mtime 排序(内容寻址 => 不能靠写入顺序)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, a+".txt"), old, old); err != nil {
		t.Fatal(err)
	}
	// 杂物:非 .txt 与子目录都不该进清单
	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := s.List()
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("清单应按 mtime 升序且只含缓存条目:%v", got)
	}
	if got := (Store{Dir: filepath.Join(s.dir(), "不存在")}).List(); got != nil {
		t.Fatalf("目录不存在应得 nil:%v", got)
	}
}

// TestMarkUncachedJSON JSON 形态:写进 _offloaded.cache_note(不假装可以取回)。
func TestMarkUncachedJSON(t *testing.T) {
	out := MarkUncached(`{"output":"x","_offloaded":{"orig_chars":3}}`, "太大了")
	if !strings.Contains(out, "cache_note") || !strings.Contains(out, "太大了") {
		t.Fatalf("应写进 _offloaded.cache_note:%s", out)
	}
}

// TestPurgeCleansTempAndIgnoresOthers 清理:超期临时文件删、杂物与子目录不动;目录不存在不报错。
func TestPurgeCleansTempAndIgnoresOthers(t *testing.T) {
	s := newStore(t)
	dir := s.dir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-30 * 24 * time.Hour)
	tmpFile := filepath.Join(dir, ".offload-stale.tmp")
	junk := filepath.Join(dir, "junk.md")
	for _, p := range []string{tmpFile, junk} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	n, err := s.Purge()
	if err != nil || n != 1 {
		t.Fatalf("应只清掉 1 个超期临时文件,got %d (%v)", n, err)
	}
	if _, err := os.Stat(tmpFile); !os.IsNotExist(err) {
		t.Fatal("超期临时文件应被删除")
	}
	if _, err := os.Stat(junk); err != nil {
		t.Fatal("非缓存扩展名的文件不该被动")
	}
	if _, err := os.Stat(sub); err != nil {
		t.Fatal("子目录不该被动")
	}
	// 目录不存在:不报错
	if n, err := (Store{Dir: filepath.Join(dir, "nope")}).Purge(); err != nil || n != 0 {
		t.Fatalf("目录不存在应静默 0:%d %v", n, err)
	}
}

// TestStoreDefaults 零值用默认目录/上限/保留期;注入的时钟与目录要生效。
func TestStoreDefaults(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	zero := Store{}
	if zero.dir() != DefaultDir() {
		t.Fatalf("缺省目录应经数据根派生: %q", zero.dir())
	}
	if zero.maxBytes() != DefaultMaxBytes || zero.retain() != DefaultRetain {
		t.Fatal("零值应回默认上限/保留期")
	}
	fixed := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	s := Store{Now: func() time.Time { return fixed }}
	if !s.now().Equal(fixed) {
		t.Fatal("注入的时钟应生效")
	}
	// 目录写不进去(路径被同名文件占着):Save 显式报错,不静默成功
	blocked := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (Store{Dir: blocked}).Save("内容"); err == nil {
		t.Fatal("目录不可用时应报错")
	}
}

// TestSaveEmpty 空内容不落盘(没有意义,还会污染缓存清单)。
func TestSaveEmpty(t *testing.T) {
	if _, err := newStore(t).Save(""); err == nil {
		t.Fatal("空内容应报错")
	}
}
