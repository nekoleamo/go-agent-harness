// Package llmjson 收口「后台摘要类请求」的解析重试与失败诊断。
//
// 为什么单独一个包:三处后台请求(会话概述 host-session-summary / 滚动摘要
// host-llm-summary / 记忆抽取 host-memory)是同一个形状 ——
// ThinkingOff + 固定 MaxTokens + 严格 JSON + 「不是合法 JSON 就再问一遍」。
//
// 而 ThinkingOff 在 llm-openai-compat 里只是「不发 reasoning_effort」,推理端点照想不误:
// 预算被思考吃光时正文为空,原实现拿**同样的预算**重发一遍必然同样空,最后把锅甩给
// 「输出不是合法 JSON」—— 用户据此无从下手(2026-12-14 会话概述 422 就是这么来的)。
//
// 本包只做两件可判定的事:
//   - 重试前按**响应实况**升一次预算(正文为空 / finish_reason=length ⇒ 抬到 Ceiling);
//   - 失败诊断只陈述观察到的事实(正文是否为空、finish_reason),不把猜测写成断言。
package llmjson

import (
	"context"
	"fmt"
	"strings"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// Ceiling 输出空间不够时抬到的预算上限(容纳推理段;正常 JSON 输出 <200 token)。
//
// 2026-12-15 由 2048 抬到 4096:v0.12.0 上线后的真实报错里,openrouter/free 这条路由
// 第二次(2048)仍被截断且**连 `{` 都没写** —— 推理端点的思考段只有上限没有下限,
// 2048 在部分模型上不够。仍然受端点自报的 MaxOutputTokens 夹取(growBudget)。
const Ceiling = 4096

// ParseError 正文仍无法解析为 JSON(重试用尽)。
//
// 与模型调用失败刻意区分:调用方要分别处理 —— 前者是「模型给了东西但不是 JSON」,
// 后者是「请求根本没成」,两者的用户可行动项完全不同。
type ParseError struct {
	Err          error
	Resp         *sdk.LLMResponse // 最后一次响应(nil = 一次都没拿到)
	Cap          int              // 夹取升档用的端点自报单次输出上限(0 = 未知)
	Budget       int              // 最后一次**实际发出**的请求用的输出预算(0 = 请求未指定预算)
	RaisedFrom   int              // >0 = 最后一次请求的预算是从这个值自动抬上来的
	PendingRaise int              // >0 = 已抬到这个值,但重试次数用完、没机会再发
}

func (e *ParseError) Error() string { return e.Err.Error() }
func (e *ParseError) Unwrap() error { return e.Err }

// BudgetText 描述**最后一次请求实际用的**输出预算(可直接拼进错误文本;无预算时返回空串)。
//
// 为什么不让调用点自己拼配置值(2026-12-15 真实报错):重试抬过档之后,配置值已经
// 不是实际值 —— v0.12.0 的错误写着「当前 400」,而那次请求实际用的是 2048。
// 用户据此去调 400 这个数字,调不动真正该看的数。
func (e *ParseError) BudgetText() string {
	if e == nil || e.Budget <= 0 {
		return ""
	}
	switch {
	case e.PendingRaise > 0:
		return fmt.Sprintf("最后一次按 %d token 请求;本可自动抬到 %d,但重试次数已用完(调大重试次数或该功能的输出上限)", e.Budget, e.PendingRaise)
	case e.Cap > 0 && e.Cap <= e.Budget:
		// 抬档恰好抬到端点上限时也要报出 Cap（之前 RaisedFrom 分支在前，漏报端点上限）。
		if e.RaisedFrom > 0 {
			return fmt.Sprintf("最后一次按 %d token 请求(已从 %d 自动抬档,且已到该端点自报的单次输出上限)", e.Budget, e.RaisedFrom)
		}
		return fmt.Sprintf("最后一次按 %d token 请求(已到该端点自报的单次输出上限)", e.Budget)
	case e.RaisedFrom > 0:
		return fmt.Sprintf("最后一次按 %d token 请求(已从 %d 自动抬档)", e.Budget, e.RaisedFrom)
	}
	return fmt.Sprintf("最后一次按 %d token 请求", e.Budget)
}

// OutputSpace 可选能力(类型断言发现,不进 sdk 契约):宿主**本地**(不发起网络)知道
// 某模型的单次输出上限。实现方只在已有缓存时给值,无缓存返 0 = 未知。
//
// 为什么需要它:growBudget 若无条件抬到 Ceiling,在上限更小的模型上会把一个「可诊断的
// 正文为空」升级成一个 400 硬错(2026-12-14 审查)。拿不到就当未知,行为回到原样。
type OutputSpace interface {
	MaxOutputTokens(model string) int
}

// Complete 发请求并把正文交给 parse 解析;失败时追加一句纠正提示重试 retries 次。
//
// 返回:成功 = (out, 最后一次响应, nil);
// 解析失败重试用尽 = (零值, 最后一次响应, *ParseError);
// 模型调用失败 / ctx 取消 = (零值, 最后一次响应, 原错误)。
func Complete[T any](ctx context.Context, ll sdk.LLMService, req *sdk.LLMRequest, retries int, parse func(string) (T, error)) (T, *sdk.LLMResponse, error) {
	var zero T
	if retries < 0 {
		retries = 0
	}
	var lastErr error
	var lastResp *sdk.LLMResponse
	var raisedFrom int       // >0 = 确实抬过档(记住抬前的值)
	initial := budgetOf(req) // 首次请求的预算:用来区分「最后一次真的抬过」与「抬了但没机会发」
	var sent, pendingRaise int
	limit := lookupCap(ll, req.Model)
	for attempt := 0; attempt <= retries; attempt++ {
		if err := ctx.Err(); err != nil {
			return zero, lastResp, err
		}
		// 记下**这一次实际发出**的预算:req.MaxTokens 会在重试前被抬档改写,
		// 结束时的请求体已经不是最后一次请求的样子了(2026-12-15 报错就谎报成配置值)。
		sent = budgetOf(req)
		if initial > 0 && sent > initial {
			if raisedFrom == 0 {
				raisedFrom = initial
			}
		} else {
			raisedFrom = 0
		}
		resp, err := ll.Complete(ctx, req, nil)
		if err != nil {
			// 抬过档之后才失败(典型:max_tokens 超过端点自报上限 → 400)不能只留一个裸协议错:
			// 那等于把「本来可诊断的输出空间不足」升级成用户看不得的调用失败。
			// 但只能写**真发生过的事**:没抬过(上限已知且不再宽)就不能说「已把预算抬到 X」
			// —— 两次请求预算相同时那句话是谎(2026-12-14 审查)。
			if raisedFrom > 0 {
				return zero, lastResp, fmt.Errorf("%w (重试时把输出预算从 %d 抬到 %d,仍失败)", err, raisedFrom, sent)
			}
			if lastResp != nil && Short(lastResp) {
				return zero, lastResp, fmt.Errorf("%w (输出空间不够,但预算已无可抬空间:按原预算重试仍失败)", err)
			}
			return zero, lastResp, err
		}
		lastResp = resp
		out, perr := parse(resp.Message.Content)
		if perr == nil {
			return out, resp, nil
		}
		lastErr = perr
		if req.MaxTokens != nil {
			if before := *req.MaxTokens; growBudget(req, resp, limit) {
				raisedFrom = before // 抬**前**的值,错误文案要用它说「从 A 抬到 B」
				if attempt == retries {
					// 抬了但已经是最后一次重试:再没有请求会用到这个值,
					// 不能把它当成「实际用过」写进错误(与前一条同一条纪律)。
					raisedFrom = 0
					pendingRaise = *req.MaxTokens
				}
			}
		}
		req.Messages = append(req.Messages,
			sdk.LLMMessage{Role: sdk.RoleUser, Content: "输出不是合法 JSON(" + perr.Error() + ")。请只输出 JSON 对象,不要任何解释或代码围栏。"})
	}
	return zero, lastResp, &ParseError{Err: lastErr, Resp: lastResp, Cap: limit,
		Budget: sent, RaisedFrom: raisedFrom, PendingRaise: pendingRaise}
}

// budgetOf 取请求实际带的输出预算(未指定回 0)。
func budgetOf(req *sdk.LLMRequest) int {
	if req == nil || req.MaxTokens == nil {
		return 0
	}
	return *req.MaxTokens
}

// Truncated 报告「输出确实被预算卡在」。与 Short 的区别:Short 还包含「正文为空但 stop」
// 这类不是预算引起的情况。调用点用它来决定要不要点名自己的配置键 —— 只在证据就是
// 「被截断」时给键名,否则就是误导。
func Truncated(resp *sdk.LLMResponse) bool {
	return resp != nil && resp.FinishReason == sdk.FinishReasonLength
}

// Short 报告这次响应是否「输出空间不够」:正文为空,或被 finish_reason=length 截断。
//
// 注意 finish_reason=length 且正文非空也属此类(JSON 被截断半截)—— 原实现只判正文为空,
// 正好漏掉这一类。
func Short(resp *sdk.LLMResponse) bool {
	if resp == nil {
		return false
	}
	return strings.TrimSpace(resp.Message.Content) == "" || resp.FinishReason == sdk.FinishReasonLength
}

// lookupCap 取宿主本地已知的单次输出上限(未实现/未知 → 0)。
//
// 约定实现方**不得因此发起网络请求**:拿不到就算未知,行为回到「抬到 Ceiling」。
func lookupCap(ll sdk.LLMService, model string) int {
	os, ok := ll.(OutputSpace)
	if !ok || model == "" {
		return 0
	}
	if v := os.MaxOutputTokens(model); v > 0 {
		return v
	}
	return 0
}

// growBudget 输出空间不够时把预算抬到 Ceiling,但**不超过端点自报的上限**。
//
// 返回是否真的抬了(调用方据此写错误文案:没抬过就不准说「已抬到」)。
// 只抬不降;MaxTokens 为 nil 时不动 —— 预算归端点默认,升档无从谈起。
// 上限已知且不高于当前预算时完全不抬:宁可重试仍拿同样的预算,也不拿一个必然 400 的请求。
func growBudget(req *sdk.LLMRequest, resp *sdk.LLMResponse, limit int) bool {
	if req.MaxTokens == nil || !Short(resp) {
		return false
	}
	target := Ceiling
	if limit > 0 && limit < target {
		target = limit
	}
	if *req.MaxTokens >= target {
		return false
	}
	v := target
	req.MaxTokens = &v
	return true
}

// Hint 按最后一次响应的**实况**给一段诊断后缀(可直接拼在错误文本尾部;无话可说返回空串)。
//
// 纪律:只断言看到的东西。正文为空可能是思考耗尽预算,也可能是 content_filter 或端点
// 就是没给内容 —— 前者才建议调大预算,别的情形只报事实。
//
// 不点名具体配置键(2026-12-14):这个函数的三个调用点里,记忆抽取的预算是硬编码的
// (manifest data 里没有 max_tokens 键),写「调 summary_max_tokens」会指到一个无处可调的
// 参数。所以这里只说方向;具体键名归各调用点(GUIDE 里有)。
// 上限未知时仍只说方向;已知时附上自报值,否则用户会以为上限是自己能无限调的。
func Hint(resp *sdk.LLMResponse, cap ...int) string {
	if resp == nil {
		return ""
	}
	known := 0
	if len(cap) > 0 && cap[0] > 0 {
		known = cap[0]
	}
	suffix := ""
	if known > 0 {
		suffix = fmt.Sprintf(";该端点自报单次输出上限 %d", known)
	}
	empty := strings.TrimSpace(resp.Message.Content) == ""
	truncated := resp.FinishReason == sdk.FinishReasonLength
	switch {
	case empty && truncated:
		return " (模型正文为空且输出被截断,finish_reason=length:思考可能耗尽了输出预算," +
			"可调大该功能的输出上限或换非推理模型" + suffix + ")"
	case empty:
		return " (模型正文为空,finish_reason=" + string(resp.FinishReason) + ":端点没有返回任何内容)"
	case truncated:
		return " (输出被输出预算截断,finish_reason=length,JSON 不完整:调大该功能的输出上限" + suffix + ")"
	}
	return ""
}
