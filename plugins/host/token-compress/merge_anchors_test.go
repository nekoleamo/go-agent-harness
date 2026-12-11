// 摘要锚点槽位(P2-2b):摘要被反复截断后,目标/未决/文件/失败四类必须还在。
package tokencompress

import (
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// TestAnchorsSurviveRepeatedMerges 反复合并 + 截断,四类锚点全长在摘要里。
//
// 反向验证:把 mergeSummary 改回 `old+seg` 直接截头尾(本批之前的行为)⇒ 下面的
// "目标"与"文件"会先被滑掉,本用例必须红。
func TestAnchorsSurviveRepeatedMerges(t *testing.T) {
	budget := 400 // limit = 200
	old := "目标:把两份汇总表按项目对位\n" + strings.Repeat("旧内容 ", 200)
	got := mergeSummary(old, "改了 internal/tooloffload/store.go,还有待确认的口径", budget)
	if !strings.Contains(got, "目标:") || !strings.Contains(got, "对位") {
		t.Fatalf("目标锚点被截掉了:%q", got)
	}
	if !strings.Contains(got, "store.go") {
		t.Fatalf("文件锚点被截掉了:%q", got)
	}
	// 再合并几轮 + 塞失败原文:锚点仍在,且不重复堆叠
	for i := 0; i < 3; i++ {
		got = mergeSummary(got, "又一段无关正文"+strings.Repeat("。", 300), budget)
	}
	got = mergeSummary(got, "ERROR: exit code 2 at plugins/tool/tool-files/read.go:88", budget)
	if !strings.Contains(got, "失败:") || !strings.Contains(got, "read.go") {
		t.Fatalf("失败锚点没进摘要:%q", got)
	}
	if n := strings.Count(got, "目标:"); n != 1 {
		t.Fatalf("目标只该出现一次,got %d:%q", n, got)
	}
	if n := len([]rune(got)); n > budget/2+8 {
		t.Fatalf("合并后仍应限长 %d(锚点段算在内),实际 %d", budget/2+8, n)
	}
}

// TestAnchorsIdempotent 同一份摘要过两遍 mergeSummary 不会自我膨胀(锚点段幂等)。
func TestAnchorsIdempotent(t *testing.T) {
	once := mergeSummary("目标:修 A", "文件 b.go 报错", 400)
	twice := mergeSummary(once, "", 400)
	if once != twice {
		t.Fatalf("空新段不该改变摘要:\n%q\n%q", once, twice)
	}
	if n := strings.Count(twice, anchorMark); n != 1 {
		t.Fatalf("锚点段只该有一段,got %d", n)
	}
}

// TestNoAnchorsKeepsOldShape 没有锚点时行为与从前一致(不为空集留空段)。
func TestNoAnchorsKeepsOldShape(t *testing.T) {
	got := mergeSummary("普通摘要", "再加一段", 400)
	if strings.Contains(got, anchorMark) {
		t.Fatalf("没有锚点就不该出现锚点段:%q", got)
	}
	if !strings.Contains(got, "普通摘要") || !strings.Contains(got, "再加一段") {
		t.Fatalf("正文应完整:%q", got)
	}
}

// TestFoldPrefersToolResults 折叠优先级:工具结果够量时先折工具结果块,块尾落在
// 工具结果边界上(不把后面的助手长文一起卷进来)。
//
// 反向验证:把 foldEnd 的 toolFirst 分支去掉(永远顺序累计)⇒ 本用例红。
func TestFoldPrefersToolResults(t *testing.T) {
	mk := func(kind string, payload any) sdk.SessionEvent {
		return sdk.SessionEvent{Kind: kind, Payload: payload}
	}
	long := strings.Repeat("助手长文。", 60)
	evs := []sdk.SessionEvent{
		mk(sdk.EventUserMessage, sdk.UserMessage{Content: "用户:先说要做什么"}),
		mk(sdk.EventAssistantMessage, sdk.AssistantMessage{Content: long}),
		mk(sdk.EventToolResult, sdk.ToolResultEvent{Name: "shell", Content: strings.Repeat("日志行\n", 200)}),
		mk(sdk.EventAssistantMessage, sdk.AssistantMessage{Content: long}),
		mk(sdk.EventUserMessage, sdk.UserMessage{Content: "用户:下一轮"}),
	}
	e := &Engine{}
	var untils []int
	w := e.Fold(evs, 0, 600, func(s sdk.RollingSummary) { untils = append(untils, s.Until) })
	if w == 0 || len(untils) == 0 {
		t.Fatal("应发生折叠")
	}
	// 第一折应止于工具结果(下标 2),不把其后的助手长文卷进来
	// (后续迭代可能继续折到那条长文 —— 那是预算还超,不是优先级错了)
	if untils[0] != 2 {
		t.Fatalf("第一折应止于工具结果(until=2),got %v", untils)
	}
}
