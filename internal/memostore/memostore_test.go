// 会话库 + 写时直通的行为测试。
//
// 这些用例守的是**边界**而不是引擎:引擎自己有 100+ 条用例。这里要钉住的是
// ① 路径派生唯一(便携)、② 只读句柄不会写、③ 写入器有界且不阻塞、④ 写完立刻可召回。
package memostore

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nekoleamo/mnemo/mnemoapi"
)

func tStore(t *testing.T) *Store {
	t.Helper()
	t.Setenv("GAH_HOME", t.TempDir())
	st, err := Open()
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// TestPathUnderHome 路径只有一条链:一律 $GAH_HOME/memory/mnemo.db。
func TestPathUnderHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GAH_HOME", home)
	if got, want := Path(), filepath.Join(home, "memory", "mnemo.db"); got != want {
		t.Fatalf("Path()=%q want %q", got, want)
	}
	if Dir() != filepath.Join(home, "memory") {
		t.Fatalf("Dir()=%q", Dir())
	}
	if Exists() {
		t.Fatal("新根下不该有库")
	}
}

// TestReadOnlyRefusesWrites 只读句柄的写路径显式失败(不静默丢弃)。
func TestReadOnlyRefusesWrites(t *testing.T) {
	st := tStore(t)
	if err := st.EnsureSource("gah", ""); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertSession(mnemoapi.SessionRow{ID: "s", SourceID: "gah", StartedAt: mnemoapi.NowMS()}); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenRead()
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer ro.Close()
	if err := ro.UpsertSession(mnemoapi.SessionRow{ID: "x"}); err != ErrReadOnly {
		t.Fatalf("只读句柄 UpsertSession 应 ErrReadOnly,得到 %v", err)
	}
	if _, err := ro.InsertEvents([]mnemoapi.EventRow{{SessionID: "s", Text: "t"}}); err != ErrReadOnly {
		t.Fatalf("只读句柄 InsertEvents 应 ErrReadOnly,得到 %v", err)
	}
	// 只读句柄仍然能检索(检索路径就该用它)
	if _, err := ro.Recall(context.Background(), "t", 3); err != nil {
		t.Fatalf("只读召回失败: %v", err)
	}
}

// TestOpenReadMissing 库不存在:返回 os.ErrNotExist(调用方据此区分"没建库"与"空结果")。
func TestOpenReadMissing(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	if _, err := OpenRead(); err == nil {
		t.Fatal("库不存在时应报错")
	} else if !os.IsNotExist(unwrapAll(err)) {
		t.Fatalf("错误链里应有 os.ErrNotExist: %v", err)
	}
}

func unwrapAll(err error) error {
	for {
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return err
		}
		next := u.Unwrap()
		if next == nil {
			return err
		}
		err = next
	}
}

// TestWriterFlushVisible 写时直通:Append 后 Flush 就能召回(不跑任何索引命令)。
func TestWriterFlushVisible(t *testing.T) {
	st := tStore(t)
	if err := st.EnsureSource("gah", ""); err != nil {
		t.Fatal(err)
	}
	w := NewWriter(st, nil)
	defer w.Close()
	now := mnemoapi.NowMS()
	w.Session(mnemoapi.SessionRow{ID: "s1", SourceID: "gah", Harness: "gah", StartedAt: now, Title: "会话一"})
	w.Append(mnemoapi.EventRow{SessionID: "s1", TS: now, Role: "user", Kind: "message", Text: "记一下 工作日历 的坑"})
	w.Flush()

	hits, err := st.Recall(context.Background(), "工作日历", 5)
	if err != nil {
		t.Fatalf("Recall: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("写入后应立刻可召回")
	}
}

// TestWriterAsyncLoop 后台自动落库(不显式 Flush):2s 内可见。
func TestWriterAsyncLoop(t *testing.T) {
	st := tStore(t)
	_ = st.EnsureSource("gah", "")
	w := NewWriter(st, nil)
	defer w.Close()
	now := mnemoapi.NowMS()
	w.Session(mnemoapi.SessionRow{ID: "s2", SourceID: "gah", StartedAt: now})
	w.Append(mnemoapi.EventRow{SessionID: "s2", TS: now, Role: "user", Kind: "message", Text: "异步落库标记词 zeta"})

	deadline := time.Now().Add(FlushInterval + 3*time.Second)
	for time.Now().Before(deadline) {
		hits, err := st.Recall(context.Background(), "zeta", 5)
		if err == nil && len(hits) > 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("后台写入器到点仍未落库")
}

// TestWriterBounded 队列有界:塞 2×QueueCap 条不阻塞、不 panic,丢弃数可观测。
func TestWriterBounded(t *testing.T) {
	st := tStore(t)
	// 不启后台循环的写入器:用 stop 直接封死后台,只测入队行为。
	w := &Writer{st: st, stop: make(chan struct{}), done: make(chan struct{}), sessions: map[string]mnemoapi.SessionRow{}}
	w.cond = sync.NewCond(&w.mu)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 2*QueueCap; i++ {
			w.Append(mnemoapi.EventRow{SessionID: "s", Text: "x"})
		}
	}()
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("Append 阻塞了:队列必须有界且丢最旧")
	}
	w.mu.Lock()
	qlen, dropped := len(w.q), w.dropped
	w.mu.Unlock()
	if qlen != QueueCap {
		t.Fatalf("队列长度应封顶在 %d,得到 %d", QueueCap, qlen)
	}
	if dropped != QueueCap {
		t.Fatalf("丢弃数应为 %d,得到 %d", QueueCap, dropped)
	}
}

// TestWriterCloseIdempotent 关闭幂等,且关闭前的剩余事件会落库。
func TestWriterCloseIdempotent(t *testing.T) {
	st := tStore(t)
	_ = st.EnsureSource("gah", "")
	w := NewWriter(st, nil)
	now := mnemoapi.NowMS()
	w.Session(mnemoapi.SessionRow{ID: "s3", SourceID: "gah", StartedAt: now})
	w.Append(mnemoapi.EventRow{SessionID: "s3", TS: now, Role: "user", Kind: "message", Text: "关闭前落库 omega"})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("二次 Close 应幂等: %v", err)
	}
	hits, err := st.Recall(context.Background(), "omega", 5)
	if err != nil || len(hits) == 0 {
		t.Fatalf("Close 应把队列落完: hits=%d err=%v", len(hits), err)
	}
}

// TestWriterFailureNotBlocking 写库失败只计数+回调,不 panic、不阻塞。
func TestWriterFailureNotBlocking(t *testing.T) {
	st := tStore(t)
	_ = st.Close() // 关掉底层:后续写入必失败
	var seen int
	var mu sync.Mutex
	w := NewWriter(st, func(error) { mu.Lock(); seen++; mu.Unlock() })
	defer w.Close()
	w.Append(mnemoapi.EventRow{SessionID: "s", Text: "会失败"})
	w.Flush()
	mu.Lock()
	got := seen
	mu.Unlock()
	_, failed := w.Stats()
	if got == 0 || failed == 0 {
		t.Fatalf("写失败应被计数并回调: cb=%d failed=%d", got, failed)
	}
}
