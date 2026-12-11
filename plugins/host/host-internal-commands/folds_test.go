// 折叠记账(P2-2c):折了几次 / 每次折掉多少字符 / 摘要总长 / 缓存失配口径。
package hostintcmd

import (
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// fixture 一条会话:用户 1 段 + 工具结果 1 段 + 两次折叠(摘要事件覆盖到不同下标)。
func foldFixture() []sdk.SessionEvent {
	return []sdk.SessionEvent{
		{Seq: 1, Kind: sdk.EventUserMessage, Payload: sdk.UserMessage{Content: strings.Repeat("需", 100)}},                   // 100
		{Seq: 2, Kind: sdk.EventToolResult, Payload: sdk.ToolResultEvent{Name: "shell", Content: strings.Repeat("日", 300)}}, // 300
		{Seq: 3, Kind: sdk.EventSummary, Payload: sdk.RollingSummary{Until: 2, Text: strings.Repeat("摘", 40), Source: sdk.SummarySourceExtract}},
		{Seq: 4, Kind: sdk.EventAssistantMessage, Payload: sdk.AssistantMessage{Content: strings.Repeat("答", 500)}}, // 500
		{Seq: 5, Kind: sdk.EventSummary, Payload: sdk.RollingSummary{Until: 4, Text: strings.Repeat("摘", 60), Source: sdk.SummarySourceExtract}},
	}
}

// TestFoldAccounting 每次折叠的"折掉字符"= 上一次 Until 之后到本次 Until 之前的载荷字符和。
//
// 反向验证:把 foldAccounting 的 prevUntil 去掉(每次都从头累计)⇒ 第一次会算成 400、
// 第二次算成 900,本用例红。
func TestFoldAccounting(t *testing.T) {
	recs := foldAccounting(foldFixture())
	if len(recs) != 2 {
		t.Fatalf("应有 2 次折叠:%+v", recs)
	}
	if recs[0].Folded != 400 || recs[0].Until != 2 || recs[0].SummarLen != 40 {
		t.Fatalf("第一次折叠: %+v(期望折掉 400 字符)", recs[0])
	}
	if recs[1].Folded != 500 || recs[1].Until != 4 || recs[1].SummarLen != 60 {
		t.Fatalf("第二次折叠: %+v(应只算上一次 Until 之后的 500)", recs[1])
	}
}

// TestFoldTextShape 输出三件事都在:次数/折掉量/摘要长度,以及缓存口径提示。
func TestFoldTextShape(t *testing.T) {
	got := foldText(foldFixture(), 7)
	for _, want := range []string{"折叠: 2 次", "共折掉", "摘要 60 字符", "缓存: 本会话已发 7 次请求"} {
		if !strings.Contains(got, want) {
			t.Fatalf("缺 %q:\n%s", want, got)
		}
	}
	// 没折过时不产生假数字
	empty := foldText(nil, 0)
	if !strings.Contains(empty, "还没折过") {
		t.Fatalf("空会话应说清没折过:%s", empty)
	}
}

// TestSummaryFieldsShapes 摘要载荷形态:值/指针/老形态(裸字符串)。
func TestSummaryFieldsShapes(t *testing.T) {
	v := sdk.RollingSummary{Until: 3, Text: "x", Source: sdk.SummarySourceExtract}
	if until, text, src := summaryFields(v); until != 3 || text != "x" || src != "extract" {
		t.Fatalf("值形态: %d %q %q", until, text, src)
	}
	if until, text, _ := summaryFields(&v); until != 3 || text != "x" {
		t.Fatalf("指针形态: %d %q", until, text)
	}
	if _, text, _ := summaryFields("旧摘要"); text != "旧摘要" {
		t.Fatalf("老形态应取字符串正文: %q", text)
	}
}
