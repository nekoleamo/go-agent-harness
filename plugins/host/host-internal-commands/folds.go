// folds.go:/context 的**折叠记账**(P2-2c)。
//
// 为什么要单独一段:折叠是"为了不炸上下文"的自动动作,它一发生,模型看的就不是原文了。
// 而此前 /context 只说"投影历史 N 条 / M 字符"—— 用户看不出"这轮为什么变少了"、
// "摘要有没有在滚雪球"、"前缀是从哪一轮开始失配的"。这三个问题各自对应下面三行。
//
// 口径(都是可复算的事实,不是估计):
//   - 折叠次数 / 每次折掉多少字符:从摘要事件回放 —— 每条摘要带 Until(覆盖到哪个事件下标),
//     相邻两次 Until 之间那段就是这一次折掉的原文;
//   - 摘要总长:最后一条摘要的正文字符数;
//   - 缓存失效轮次:复用 /cache 的前缀指纹口径(只有 changed 才算失配;appended 是正常的
//     尾部追加,不算)。
package hostintcmd

import (
	"fmt"
	"strings"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// foldRecord 一次折叠。
type foldRecord struct {
	Seq       uint64 // 摘要事件自己的 Seq
	Until     int    // 覆盖到哪个事件下标(不含)
	Folded    int    // 这次折掉的原文**字符数**(从被折的事件载荷累计)
	SummarLen int    // 折叠后累计摘要的字符数
	Source    string // extract | llm(模型摘要)
}

// foldAccounting 从事件流算出折叠账。
func foldAccounting(evs []sdk.SessionEvent) []foldRecord {
	var out []foldRecord
	prevUntil := -1
	for _, ev := range evs {
		if ev.Kind != sdk.EventSummary {
			continue
		}
		until, text, source := summaryFields(ev.Payload)
		folded := 0
		for i := prevUntil + 1; i < until && i < len(evs); i++ {
			folded += payloadChars(evs[i].Payload)
		}
		out = append(out, foldRecord{
			Seq: ev.Seq, Until: until, Folded: folded,
			SummarLen: len([]rune(text)), Source: source,
		})
		prevUntil = until
	}
	return out
}

// summaryFields 取摘要事件的 (until, 正文, 来源) —— 兼容值/指针与老形态(字符串正文)。
func summaryFields(p any) (int, string, string) {
	switch v := p.(type) {
	case sdk.RollingSummary:
		return v.Until, v.Text, string(v.Source)
	case *sdk.RollingSummary:
		if v != nil {
			return v.Until, v.Text, string(v.Source)
		}
	case string:
		return 0, v, ""
	}
	return 0, sdk.SummaryText(p), ""
}

// payloadChars 单个事件进模型投影的字符量(与 token-compress 的 approxEv 同口径:
// 只算真正进投影的三种载荷;标记类事件为 0)。
func payloadChars(p any) int {
	switch v := p.(type) {
	case sdk.UserMessage:
		return len([]rune(v.Content))
	case sdk.AssistantMessage:
		return len([]rune(v.Content))
	case sdk.ToolResultEvent:
		return len([]rune(v.Content))
	case *sdk.ToolResultEvent:
		if v != nil {
			return len([]rune(v.Content))
		}
	}
	return 0
}

// foldText 渲染折叠记账段(无折叠时给一句"没折过",不留空段)。
func foldText(evs []sdk.SessionEvent, turns int) string {
	recs := foldAccounting(evs)
	var sb strings.Builder
	if len(recs) == 0 {
		sb.WriteString("折叠: 还没折过(投影里全是原文)\n")
	} else {
		total := 0
		for _, r := range recs {
			total += r.Folded
		}
		fmt.Fprintf(&sb, "折叠: %d 次 / 共折掉 %s 字符;摘要 %s 字符(%.0f%% 于被折原文)\n",
			len(recs), fmtK(total), fmtK(recs[len(recs)-1].SummarLen),
			ratioPct(recs[len(recs)-1].SummarLen, total))
		// 最近三次逐次列出(更多也没人看,且会把诊断本身撑长)
		start := 0
		if len(recs) > 3 {
			start = len(recs) - 3
		}
		for _, r := range recs[start:] {
			src := r.Source
			if src == "" {
				src = "extract"
			}
			fmt.Fprintf(&sb, "  ↳ #%d 折到事件 %d:折掉 %s 字符(%s,摘要 %s)\n",
				r.Seq, r.Until, fmtK(r.Folded), src, fmtK(r.SummarLen))
		}
	}
	sb.WriteString(cacheMissText(turns))
	return sb.String()
}

// cacheMissText 缓存失配轮次(与 /cache 同口径:changed 才算,appended 是正常的尾部追加)。
func cacheMissText(turns int) string {
	return fmt.Sprintf("缓存: 本会话已发 %d 次请求(前缀失配见 /cache;+ 是正常追加,✗ 才是失配)\n", turns)
}

// ratioPct 百分比(分母 0 时返回 0,不产生 NaN)。
func ratioPct(part, total int) float64 {
	if total <= 0 {
		return 0
	}
	return float64(part) * 100 / float64(total)
}
