// 写时直通的端到端用例(P4-4c 验收):新会话 3 轮后**不跑任何索引命令**即可检索到。
//
// 反向验证(做过):把 appendLocked 里的 l.feed.feed(...) 注释掉 ⇒ 本条红。
package sessionlog

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/nekoleamo/go-agent-harness/internal/memostore"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// waitHits 等记忆库出现命中(写入器是异步的:2s 到点或满批落库)。
func waitHits(t *testing.T, query string) {
	t.Helper()
	deadline := time.Now().Add(memostore.FlushInterval + 4*time.Second)
	for time.Now().Before(deadline) {
		st, err := memostore.OpenRead()
		if err == nil {
			hits, rerr := st.Recall(context.Background(), query, 5)
			_ = st.Close()
			if rerr == nil && len(hits) > 0 {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("等了 %v 仍没检索到 %q(写时直通没生效)", memostore.FlushInterval, query)
}

func TestMemofeedWriteThrough(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GAH_HOME", home)
	path := filepath.Join(home, "sessions", "proj.jsonl")
	l := newLog("")
	l.feed = newMemofeed(func(string) {})
	defer l.feed.Close()
	l.SetPath(path)

	// 3 轮真实形态的对话(用户/助手/工具),不调任何索引命令
	_ = l.Append(sdk.SessionEvent{Kind: sdk.EventUserMessage, Payload: sdk.UserMessage{Content: "第一轮:沙箱校验为什么不生效"}})
	_ = l.Append(sdk.SessionEvent{Kind: sdk.EventAssistantMessage, Payload: sdk.AssistantMessage{Content: "因为宿主没装配 ctx.sandbox"}})
	_ = l.Append(sdk.SessionEvent{Kind: sdk.EventUserMessage, Payload: sdk.UserMessage{Content: "第二轮:那怎么开"}})

	waitHits(t, "沙箱校验")

	st, err := memostore.OpenRead()
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer st.Close()
	hits, err := st.Recall(context.Background(), "沙箱校验", 5)
	if err != nil || len(hits) == 0 {
		t.Fatalf("召回失败: %v", err)
	}
	if hits[0].SessionID != "proj" {
		t.Fatalf("会话 id 应取自文件名: %q", hits[0].SessionID)
	}
}

// TestMemofeedDisabledWhenNoHome GAH_HOME 指向不可写位置时:会话照常落盘,只是不索引。
func TestMemofeedDisabledWhenNoHome(t *testing.T) {
	t.Setenv("GAH_HOME", "/dev/null/nope")
	l := newLog("")
	mf := newMemofeed(func(string) {})
	defer mf.Close()
	l.feed = mf
	l.SetPath(filepath.Join(t.TempDir(), "s.jsonl"))
	if err := l.Append(sdk.SessionEvent{Kind: sdk.EventUserMessage, Payload: sdk.UserMessage{Content: "x"}}); err != nil {
		t.Fatalf("记忆库不可用时会话落盘不能失败: %v", err)
	}
	if mf.enabled() {
		t.Fatal("库打不开时应保持停用")
	}
}
