// 保留期与只读历史语料(4h/4i 的机制面)。
package memostore

import (
	"errors"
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
