// 检索面:项目收窄、最近会话、事件条数。
package memostore

import (
	"context"
	"testing"

	"github.com/nekoleamo/mnemo/mnemoapi"
)

func seedSessions(t *testing.T, st *Store) {
	t.Helper()
	if err := st.EnsureSource(SourceID, ""); err != nil {
		t.Fatal(err)
	}
	now := mnemoapi.NowMS()
	for _, s := range []struct{ id, project, text string }{
		{"proj-a", "proj-a", "沙箱校验为什么不生效"},
		{"proj-b", "proj-b", "沙箱校验另一个项目里也问过"},
		{"proj-a.2", "proj-a", "无关内容 gamma"},
	} {
		if err := st.UpsertSession(mnemoapi.SessionRow{ID: s.id, SourceID: SourceID, Project: s.project, StartedAt: now}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.InsertEvents([]mnemoapi.EventRow{{SessionID: s.id, TS: now, Role: "user", Kind: "user/message", Text: s.text}}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQueryProjectFilter(t *testing.T) {
	st := tStore(t)
	seedSessions(t, st)

	all, err := st.Query(context.Background(), "沙箱校验", 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("跨项目应命中 2 个会话,得到 %d", len(all))
	}
	one, err := st.Query(context.Background(), "沙箱校验", 10, "proj-b")
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 || one[0].SessionID != "proj-b" {
		t.Fatalf("项目收窄失败: %+v", one)
	}
	none, err := st.Query(context.Background(), "沙箱校验", 10, "proj-zzz")
	if err != nil {
		t.Fatal(err)
	}
	if len(none) != 0 {
		t.Fatalf("不存在的项目应返回空: %+v", none)
	}
}

func TestRecentAndFrames(t *testing.T) {
	st := tStore(t)
	seedSessions(t, st)
	recent, err := st.Recent(10, "proj-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 2 {
		t.Fatalf("proj-a 应有 2 个会话: %+v", recent)
	}
	if recent[0].Matches == 0 {
		t.Fatal("空查询模式下 matches 应是事件条数")
	}
	frames, err := st.Frames([]string{"proj-a", "proj-a.2", "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if frames["proj-a"] != 1 || frames["proj-a.2"] != 1 {
		t.Fatalf("frames 不对: %+v", frames)
	}
	if _, ok := frames["missing"]; ok {
		t.Fatalf("不存在的会话不该出现: %+v", frames)
	}
	// 空查询走 Recent(同一入口)
	viaQuery, err := st.Query(context.Background(), "  ", 10, "proj-b")
	if err != nil || len(viaQuery) != 1 {
		t.Fatalf("空查询应走最近会话: n=%d err=%v", len(viaQuery), err)
	}
}
