// 保留期与只读历史语料(4h/4i 的机制面)。
package memostore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nekoleamo/mnemo/mnemoapi"
)

func TestPruneKeepsRecent(t *testing.T) {
	st := tStore(t)
	if err := st.EnsureSource(SourceID, ""); err != nil {
		t.Fatal(err)
	}
	now := mnemoapi.NowMS()
	old := time.Now().Add(-400 * 24 * time.Hour).UnixMilli()
	for _, s := range []struct {
		id    string
		start int64
	}{{"fresh", now}, {"stale", old}} {
		if err := st.UpsertSession(mnemoapi.SessionRow{ID: s.id, SourceID: SourceID, StartedAt: s.start}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.InsertEvents([]mnemoapi.EventRow{{SessionID: s.id, TS: s.start, Role: "user", Kind: "user/message", Text: "内容 " + s.id}}); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := st.Prune(180)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if rep.Sessions != 1 || rep.Events != 1 {
		t.Fatalf("应只删 1 个旧会话: %+v", rep)
	}
	var fresh, stale int
	_ = st.db.R().QueryRow(`SELECT COUNT(*) FROM sessions WHERE id='fresh'`).Scan(&fresh)
	_ = st.db.R().QueryRow(`SELECT COUNT(*) FROM sessions WHERE id='stale'`).Scan(&stale)
	if fresh != 1 || stale != 0 {
		t.Fatalf("删错了会话: fresh=%d stale=%d", fresh, stale)
	}
	// 幂等:再跑一次无事可做
	if rep2, err := st.Prune(180); err != nil || rep2.Sessions != 0 {
		t.Fatalf("二次 Prune 应无事可做: %+v err=%v", rep2, err)
	}
	// 只读句柄拒绝
	ro, err := OpenRead()
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.Prune(180); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("只读句柄应拒绝 Prune: %v", err)
	}
}

func TestPruneDefaultDays(t *testing.T) {
	st := tStore(t)
	rep, err := st.Prune(0)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Days != DefaultRetentionDays {
		t.Fatalf("默认保留期应为 %d 天,得到 %d", DefaultRetentionDays, rep.Days)
	}
}

func TestHistoryNotesReadOnly(t *testing.T) {
	st := tStore(t)
	h := st.History()
	if err := h.Add("proj", "decision", "想写进历史库"); !errors.Is(err, ErrHistoryReadOnly) {
		t.Fatalf("写历史笔记应被显式拒绝: %v", err)
	}
	if err := h.Delete(1); !errors.Is(err, ErrHistoryReadOnly) {
		t.Fatalf("删历史笔记应被显式拒绝: %v", err)
	}
	if _, err := h.List("", 0); err != nil {
		t.Fatalf("读历史笔记应可用: %v", err)
	}
	if st.Size() <= 0 {
		t.Fatal("Size() 应报出库文件大小")
	}
}

// TestPortableAfterCopy 便携纪律:整个数据根拷到另一个路径后,记忆仍可读。
// (库文件里不能有任何绝对路径;这条正是"拷走换机还能用"的那个承诺。)
func TestPortableAfterCopy(t *testing.T) {
	st := tStore(t)
	if err := st.EnsureSource(SourceID, ""); err != nil {
		t.Fatal(err)
	}
	now := mnemoapi.NowMS()
	if err := st.UpsertSession(mnemoapi.SessionRow{ID: "p", SourceID: SourceID, StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertEvents([]mnemoapi.EventRow{{SessionID: "p", TS: now, Role: "user", Kind: "user/message", Text: "便携性探针 omega"}}); err != nil {
		t.Fatal(err)
	}
	src := filepath.Dir(Path()) // $GAH_HOME/memory

	// 拷到新根下的同名位置(模拟换机/搬目录)
	newHome := t.TempDir()
	dst := filepath.Join(newHome, "memory")
	if err := copyTree(src, dst); err != nil {
		t.Fatalf("拷贝数据根: %v", err)
	}
	t.Setenv("GAH_HOME", newHome)
	st2, err := OpenRead()
	if err != nil {
		t.Fatalf("新根下只读打开: %v", err)
	}
	defer st2.Close()
	hits, err := st2.Recall(context.Background(), "omega", 5)
	if err != nil || len(hits) == 0 {
		t.Fatalf("搬目录后召回失败: hits=%d err=%v", len(hits), err)
	}
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		rel, rerr := filepath.Rel(src, p)
		if rerr != nil {
			return rerr
		}
		out := filepath.Join(dst, rel)
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		if rerr := os.MkdirAll(filepath.Dir(out), 0o755); rerr != nil {
			return rerr
		}
		return os.WriteFile(out, b, 0o644)
	})
}

// TestHistoryNotesCarrySource 双源可分辨:历史笔记的每条都带来源标记。
// 反向验证(做过):把 List 里那行 n.Source = SourceHistory 去掉 ⇒ 本条红。
func TestHistoryNotesCarrySource(t *testing.T) {
	st := tStore(t)
	if _, err := InsertHistoryNoteForTest(st, "proj", "decision", "历史里的一条结论"); err != nil {
		t.Fatalf("造历史笔记: %v", err)
	}
	notes, err := st.History().List("", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 {
		t.Fatalf("应读到 1 条历史笔记: %d", len(notes))
	}
	if notes[0].Source != SourceHistory {
		t.Fatalf("历史笔记必须带来源标记(否则与 gah 结论层分不清): %+v", notes[0])
	}
}
