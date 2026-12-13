// 写时直通的端到端用例(P4-4c 验收):新会话 3 轮后**不跑任何索引命令**即可检索到。
//
// 反向验证(做过):把 appendLocked 里的 l.feed.feed(...) 注释掉 ⇒ 本条红。
package sessionlog

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nekoleamo/go-agent-harness/core/ctx"
	"github.com/nekoleamo/go-agent-harness/core/event"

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
	// 父级是普通文件 ⇒ 三平台都建不出目录(替代写死的 /dev/null/nope:Windows 上它有权限建)。
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GAH_HOME", filepath.Join(blocker, "home"))
	l := newLog("")
	mf := newMemofeed(func(string) {})
	defer mf.Close()
	l.feed = mf
	l.SetPath(filepath.Join(t.TempDir(), "s.jsonl"))
	defer l.Close() // 不关的话 jsonl 句柄一直开着(Windows 上 TempDir 清理会红)
	if err := l.Append(sdk.SessionEvent{Kind: sdk.EventUserMessage, Payload: sdk.UserMessage{Content: "x"}}); err != nil {
		t.Fatalf("记忆库不可用时会话落盘不能失败: %v", err)
	}
	if mf.enabled() {
		t.Fatal("库打不开时应保持停用")
	}
}

// TestMemofeedBackfill 首启导入:已有 jsonl → 打开库、导入、Close **等它落定**。
//
// 为什么要有这条:backfillOnce 的 goroutine 此前没有任何用例覆盖(本包 61.9%),而 Close
// 不等它 —— 2026-12-13 发布 CI 在 Windows 上因此 TempDir 清理失败(删不掉仍被查询持有的
// mnemo.db)。现在 Close 会等后台导入跑完,顺带让这段路径在覆盖率里变成确定值。
func TestMemofeedBackfill(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GAH_HOME", home)
	dir := filepath.Join(home, "sessions")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 用真实事件形态造一条"上次留下"的会话(与生产同一份序列化,不手写 JSON)
	l := newLog("")
	l.SetPath(filepath.Join(dir, "proj-old.jsonl"))
	if err := l.Append(sdk.SessionEvent{Kind: sdk.EventUserMessage, Payload: sdk.UserMessage{Content: "上周讨论过:缓存保留期定几天"}}); err != nil {
		t.Fatal(err)
	}
	l.Close()

	// hasSessionFiles 的三个分支:有 .jsonl / 空目录 / 不存在的目录
	if !hasSessionFiles(dir) {
		t.Fatal("目录里有 .jsonl 应返回 true")
	}
	if err := os.MkdirAll(filepath.Join(home, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if hasSessionFiles(filepath.Join(home, "empty")) {
		t.Fatal("空目录应返回 false(不因一次启动就建空库)")
	}
	if hasSessionFiles(filepath.Join(home, "nope")) {
		t.Fatal("不存在的目录应返回 false")
	}

	mf := newMemofeed(func(string) {})
	mf.backfillOnce(dir)
	mf.Close() // 等后台导入跑完再关库(这条等待正是 Windows 上原来失败的点)

	st, err := memostore.OpenRead()
	if err != nil {
		t.Fatalf("首启导入后库应存在: %v", err)
	}
	defer st.Close()
	hits, err := st.Recall(context.Background(), "缓存保留期", 5)
	if err != nil || len(hits) == 0 {
		t.Fatalf("首启导入的历史应可检索: %v %v", err, hits)
	}
}

// TestPluginStartAndDispose 插件生命周期:Start(无 data.path = 内存)→ 落盘打开库 →
// Disposer 把写入器与库一起关掉。卸载链那 4 行以前在单测里从未执行过(覆盖率盲区),
// 而它正是「关库」的唯一入口 —— Windows 上 TempDir 清理失败的根因就在这条链上。
func TestPluginStartAndDispose(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	logger := slog.New(slog.DiscardHandler)
	c := ctx.New(logger, event.New(logger))
	p := &Plugin{}
	if p.Name() != "host-session-log" {
		t.Fatalf("插件名不对: %q", p.Name())
	}
	dis, err := p.Start(c, &sdk.Manifest{})
	if err != nil {
		t.Fatal(err)
	}
	var lg sdk.SessionLogs
	if err := c.Inject("ctx.sessionLogs", &lg); err != nil {
		t.Fatal(err)
	}
	// 从注册表取实例(需要落盘路径):Release 归零后落盘并从表里移除
	memPath := filepath.Join(sdk.Home(), "sessions", "mem.jsonl")
	if _, err := lg.Acquire(memPath, "mem"); err != nil {
		t.Fatal(err)
	}
	lg.Release(memPath)
	lg.Release(memPath) // 幂等(未持有 = no-op)
	// 落盘实例:Append 会喂给记忆库(第一次打开库,第二次走 open 的早退分支)
	l := newLog(filepath.Join(sdk.Home(), "sessions", "proj-x.jsonl"))
	l.feed = newMemofeed(func(string) {})
	defer l.feed.Close()
	defer l.Close() // jsonl 句柄也要关(Windows 上 TempDir 清理会红)
	if err := l.Append(sdk.SessionEvent{Kind: sdk.EventUserMessage, Payload: sdk.UserMessage{Content: "生命周期用例"}}); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(sdk.SessionEvent{Kind: sdk.EventUserMessage, Payload: sdk.UserMessage{Content: "第二轮"}}); err != nil {
		t.Fatal(err)
	}
	dis() // 关键:卸载链把 memofeed/写入器/库都关掉(以前没有用例走到这里)
	dis() // 幂等:重复卸载不 panic、不重复关
}

// TestMemofeedFeedEdges feed 的两种早退:空参数、已关闭。
func TestMemofeedFeedEdges(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	mf := newMemofeed(func(string) {})
	mf.feed("", []byte("x")) // 空路径
	mf.feed("a.jsonl", nil)  // 空行
	mf.Close()
	mf.feed("a.jsonl", []byte("{}")) // 已关闭:不再开库
	if mf.enabled() {
		t.Fatal("Close 后不该启用")
	}
	if _, err := os.Stat(filepath.Join(sdk.Home(), "memory", "mnemo.db")); !os.IsNotExist(err) {
		t.Fatalf("只喂空数据不该建库: %v", err)
	}
}
