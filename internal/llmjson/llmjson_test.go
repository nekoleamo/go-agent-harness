// llmjson 单测:升档条件、诊断口径(只陈述事实)、错误分类。
package llmjson

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// fakeLLM 按序回放预设响应,并逐次记下调用时的 MaxTokens 值。
//
// 为什么记值拷贝而不是指针:升档是**换指针**(req.MaxTokens = &v),拿着旧指针去看
// 会永远看到 400,用例就变成摆设。
type fakeLLM struct {
	replies  []string
	finishes []sdk.FinishReason
	errs     []error
	cap      int // >0 时本 stub 实现 OutputSpace(模拟宿主自报上限)
	calls    int
	toks     []int // 每次调用时的 MaxTokens(-1 = nil)
}

// MaxOutputTokens 实现 llmjson.OutputSpace(仅当 cap>0 时该值会被读到)。
func (l *fakeLLM) MaxOutputTokens(string) int { return l.cap }

func (l *fakeLLM) RegisterAdapter(sdk.LLMAdapter) sdk.Disposer { return func() {} }
func (l *fakeLLM) SetModel(string)                             {}
func (l *fakeLLM) Model() string                               { return "stub" }
func (l *fakeLLM) List() []string                              { return nil }
func (l *fakeLLM) SetProvider(string, string) error            { return nil }
func (l *fakeLLM) UnsetProvider(string) error                  { return nil }
func (l *fakeLLM) ResetProvider() error                        { return nil }
func (l *fakeLLM) ProviderInfo() (string, string, bool)        { return "", "", false }
func (l *fakeLLM) ListModels() ([]sdk.ModelInfo, error)        { return nil, nil }
func (l *fakeLLM) SetThinking(sdk.ThinkingLevel)               {}
func (l *fakeLLM) Thinking() sdk.ThinkingLevel                 { return sdk.ThinkingOff }

func (l *fakeLLM) Complete(_ context.Context, req *sdk.LLMRequest, _ func(sdk.LLMStreamEvent) error) (*sdk.LLMResponse, error) {
	i := l.calls
	l.calls++
	if req.MaxTokens == nil {
		l.toks = append(l.toks, -1)
	} else {
		l.toks = append(l.toks, *req.MaxTokens)
	}
	if i < len(l.errs) && l.errs[i] != nil {
		return nil, l.errs[i]
	}
	content := ""
	if i < len(l.replies) {
		content = l.replies[i]
	}
	finish := sdk.FinishReasonStop
	if i < len(l.finishes) {
		finish = l.finishes[i]
	}
	return &sdk.LLMResponse{Message: sdk.LLMMessage{Role: sdk.RoleAssistant, Content: content}, FinishReason: finish}, nil
}

func newReq(tok int) *sdk.LLMRequest {
	return &sdk.LLMRequest{
		Model:     "stub",
		Messages:  []sdk.LLMMessage{{Role: sdk.RoleUser, Content: "x"}},
		MaxTokens: &tok,
	}
}

func parseOne(s string) (string, error) {
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		return "", errors.New("未找到 JSON 对象")
	}
	return s, nil
}

// 正文为空 + length = 输出空间不够:重试前必须抬预算,否则第二次必然同样空。
func TestCompleteRaisesBudgetOnEmptyBody(t *testing.T) {
	ll := &fakeLLM{
		replies:  []string{"", `{"ok":1}`},
		finishes: []sdk.FinishReason{sdk.FinishReasonLength, sdk.FinishReasonStop},
	}
	req := newReq(400)

	out, _, err := Complete(context.Background(), ll, req, 1, parseOne)
	if err != nil {
		t.Fatal(err)
	}
	if out != `{"ok":1}` {
		t.Fatalf("out = %q", out)
	}
	if len(ll.toks) != 2 || ll.toks[0] != 400 || ll.toks[1] != Ceiling {
		t.Fatalf("首次应 400、重试应升到 %d: %v", Ceiling, ll.toks)
	}
	// 重试前确实追加了一条纠正提示(初始 1 条 → 第二次请求里 2 条)
	if len(req.Messages) != 2 {
		t.Fatalf("重试前应追加一条纠正提示: %d 条", len(req.Messages))
	}
}

// 正文非空但被 length 截断(JSON 半截)同属"输出空间不够" —— 原实现只判正文为空会漏掉。
func TestCompleteRaisesBudgetOnTruncatedNonEmpty(t *testing.T) {
	ll := &fakeLLM{
		replies:  []string{`{"ok":`, `{"ok":1}`},
		finishes: []sdk.FinishReason{sdk.FinishReasonLength, sdk.FinishReasonStop},
	}
	req := newReq(400)

	if _, _, err := Complete(context.Background(), ll, req, 1, parseOne); err != nil {
		t.Fatal(err)
	}
	if ll.toks[1] != Ceiling {
		t.Fatalf("截断但非空也应升档: %v", ll.toks)
	}
}

// 预算已在上限之上:不再改动(只抬不降)。
func TestCompleteNeverLowersBudget(t *testing.T) {
	ll := &fakeLLM{replies: []string{"", `{"ok":1}`}}
	req := newReq(4096)

	if _, _, err := Complete(context.Background(), ll, req, 1, parseOne); err != nil {
		t.Fatal(err)
	}
	if ll.toks[0] != 4096 || ll.toks[1] != 4096 {
		t.Fatalf("不应改动已超上限的预算: %v", ll.toks)
	}
}

// ParseError 里的预算必须是**最后一次实际发出**的那一个(不是配置值,也不是抬了没发出去的值)。
//
// 2026-12-15 真实报错:v0.12.0 写「当前 400」而最后一次请求用的是 2048 —— 用户据此
// 去调 400 这个数字,碰不到真正该看的数。
func TestParseErrorBudgetIsLastSentBudget(t *testing.T) {
	cases := []struct {
		name    string
		budget  int
		raised  int
		pending int
		cap     int
		want    string
	}{
		{"抬过档且用上", 4096, 400, 0, 0, "最后一次按 4096 token 请求(已从 400 自动抬档)"},
		{"抬了但重试次数用完", 400, 0, 4096, 0, "最后一次按 400 token 请求;本可自动抬到 4096,但重试次数已用完(调大重试次数或该功能的输出上限)"},
		{"已到端点自报上限", 400, 0, 0, 400, "最后一次按 400 token 请求(已到该端点自报的单次输出上限)"},
		{"抬档恰好抬到端点上限（Cap 不得漏报）", 4096, 400, 0, 4096,
			"最后一次按 4096 token 请求(已从 400 自动抬档,且已到该端点自报的单次输出上限)"},
		{"无预算", 0, 0, 0, 0, ""},
	}
	for _, c := range cases {
		pe := &ParseError{Budget: c.budget, RaisedFrom: c.raised, PendingRaise: c.pending, Cap: c.cap}
		if got := pe.BudgetText(); got != c.want {
			t.Fatalf("%s: BudgetText = %q, want %q", c.name, got, c.want)
		}
	}
}

// 两次都截断:最后一次用 Ceiling,且抬档轨迹 400 → Ceiling 要能报出来。
func TestCompleteReportsRaiseUsedByRetry(t *testing.T) {
	ll := &fakeLLM{
		replies:  []string{"", ""},
		finishes: []sdk.FinishReason{sdk.FinishReasonLength, sdk.FinishReasonLength},
	}
	_, _, err := Complete(context.Background(), ll, newReq(400), 1, parseOne)
	var pe *ParseError
	if !errors.As(err, &pe) {
		t.Fatalf("应回来 ParseError: %v", err)
	}
	if pe.Budget != Ceiling || pe.RaisedFrom != 400 {
		t.Fatalf("Budget=%d RaisedFrom=%d, want %d/400", pe.Budget, pe.RaisedFrom, Ceiling)
	}
	if strings.Contains(pe.BudgetText(), "400 token") {
		t.Fatalf("不得把抬前的值报成实际值: %q", pe.BudgetText())
	}
}

// 重试次数为 0:抬档发生了但没有请求用过它 ⇒ 报「本可抬到」而不是「已抬到」。
func TestCompletePendingRaiseWhenNoRetryLeft(t *testing.T) {
	ll := &fakeLLM{replies: []string{""}, finishes: []sdk.FinishReason{sdk.FinishReasonLength}}
	_, _, err := Complete(context.Background(), ll, newReq(400), 0, parseOne)
	var pe *ParseError
	if !errors.As(err, &pe) {
		t.Fatalf("应回来 ParseError: %v", err)
	}
	if pe.Budget != 400 || pe.RaisedFrom != 0 || pe.PendingRaise != Ceiling {
		t.Fatalf("Budget=%d RaisedFrom=%d Pending=%d, want 400/0/%d", pe.Budget, pe.RaisedFrom, pe.PendingRaise, Ceiling)
	}
}

// MaxTokens 为 nil(预算归端点默认)时不做任何假定。
func TestCompleteNilMaxTokensUntouched(t *testing.T) {
	ll := &fakeLLM{replies: []string{"", `{"ok":1}`}}
	req := &sdk.LLMRequest{Messages: []sdk.LLMMessage{{Role: sdk.RoleUser, Content: "x"}}}

	if _, _, err := Complete(context.Background(), ll, req, 1, parseOne); err != nil {
		t.Fatal(err)
	}
	if req.MaxTokens != nil {
		t.Fatal("nil 预算不应被凭空设定")
	}
	if ll.toks[1] != -1 {
		t.Fatalf("两次都应是 nil: %v", ll.toks)
	}
}

// 模型调用失败必须原样透传(不是 ParseError),调用方据此分"请求没成"与"输出不是 JSON"。
func TestCompleteModelErrorPassThrough(t *testing.T) {
	boom := errors.New("boom")
	ll := &fakeLLM{errs: []error{boom}}
	_, _, err := Complete(context.Background(), ll, newReq(400), 1, parseOne)
	if !errors.Is(err, boom) {
		t.Fatalf("应透传模型错误: %v", err)
	}
	var pe *ParseError
	if errors.As(err, &pe) {
		t.Fatal("模型调用失败不应归为 ParseError")
	}
	if ll.calls != 1 {
		t.Fatalf("模型失败不应重试: %d", ll.calls)
	}
}

// 重试用尽:返回 ParseError 且携带最后一次响应(诊断要用)。
func TestCompleteParseErrorCarriesResp(t *testing.T) {
	ll := &fakeLLM{
		replies:  []string{"", ""},
		finishes: []sdk.FinishReason{sdk.FinishReasonLength, sdk.FinishReasonLength},
	}
	_, resp, err := Complete(context.Background(), ll, newReq(400), 1, parseOne)
	var pe *ParseError
	if !errors.As(err, &pe) {
		t.Fatalf("应为 ParseError: %v", err)
	}
	if pe.Resp == nil || resp == nil || pe.Resp != resp {
		t.Fatal("应携带最后一次响应")
	}
	if ll.calls != 2 {
		t.Fatalf("重试 1 次应共 2 次调用: %d", ll.calls)
	}
}

// retries<0 视为 0(调用方的配置错误不该变成无限循环)。
func TestCompleteNegativeRetries(t *testing.T) {
	ll := &fakeLLM{replies: []string{"no"}}
	_, _, err := Complete(context.Background(), ll, newReq(400), -3, parseOne)
	if err == nil || ll.calls != 1 {
		t.Fatalf("应只调一次: calls=%d err=%v", ll.calls, err)
	}
}

// 诊断只陈述事实:同一句"正文为空"不该被说成确定的成因。
func TestHint(t *testing.T) {
	resp := func(content string, finish sdk.FinishReason) *sdk.LLMResponse {
		return &sdk.LLMResponse{Message: sdk.LLMMessage{Content: content}, FinishReason: finish}
	}
	cases := []struct {
		name    string
		resp    *sdk.LLMResponse
		want    []string
		notWant []string
	}{
		{"空+length", resp("", sdk.FinishReasonLength), []string{"正文为空", "finish_reason=length", "输出上限"}, []string{"summary_max_tokens"}},
		{"空+stop(不得断言是思考)", resp("", sdk.FinishReasonStop), []string{"正文为空", "finish_reason=stop"}, []string{"思考"}},
		{"空+content_filter", resp("   ", sdk.FinishReasonContentFilter), []string{"正文为空", "content_filter"}, []string{"思考"}},
		{"非空+length(JSON 被截断)", resp(`{"a":`, sdk.FinishReasonLength), []string{"截断", "finish_reason=length", "输出上限"}, []string{"正文为空"}},
		{"非空+stop(无可奉告)", resp(`{"a":1}`, sdk.FinishReasonStop), nil, nil},
		{"nil", nil, nil, nil},
	}
	for _, c := range cases {
		got := Hint(c.resp)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Fatalf("%s: Hint 应含 %q,得 %q", c.name, w, got)
			}
		}
		for _, w := range c.notWant {
			if strings.Contains(got, w) {
				t.Fatalf("%s: Hint 不该含 %q,得 %q", c.name, w, got)
			}
		}
	}
}

// 端点自报上限参与夹取:未知→Ceiling;已知且更小→夹到该上限;已知且不高于当前预算→不抬。
func TestCompleteClampsRaiseToKnownOutputLimit(t *testing.T) {
	cases := []struct {
		name string
		cap  int
		from int
		want int // 第二次调用的预算(-1 = 不应有第二次)
	}{
		{"未知用 Ceiling", 0, 400, Ceiling},
		{"自报 1024 夹到 1024", 1024, 400, 1024},
		{"自报 8192 仍用 Ceiling", 8192, 400, Ceiling},
		// 预算已在自报上限上:再抬就是必然的 400,不如拿原预算重发一次(诊断仍可用)
		{"预算已等于上限不抬", 400, 400, 400},
	}
	for _, c := range cases {
		ll := &fakeLLM{
			replies:  []string{"", `{"ok":1}`},
			finishes: []sdk.FinishReason{sdk.FinishReasonLength, sdk.FinishReasonStop},
			cap:      c.cap,
		}
		req := newReq(c.from)
		req.Model = "cap-" + c.name // 隔开包级缓存(若有)
		if _, _, err := Complete(context.Background(), ll, req, 1, parseOne); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(ll.toks) < 2 || ll.toks[1] != c.want {
			t.Fatalf("%s: 重试预算应为 %d,得 %v", c.name, c.want, ll.toks)
		}
	}
}

// 自报上限要随诊断一并告知(否则用户以为上限可以无限调)。
func TestHintMentionsKnownCap(t *testing.T) {
	resp := &sdk.LLMResponse{Message: sdk.LLMMessage{Content: ""}, FinishReason: sdk.FinishReasonLength}
	got := Hint(resp, 1024)
	if !strings.Contains(got, "1024") {
		t.Fatalf("Hint 应带自报上限: %q", got)
	}
	if strings.Contains(Hint(resp), "1024") || strings.Contains(Hint(resp, 0), "自报") {
		t.Fatal("未知上限时不应凭空报一个")
	}
}

// 抬档后的重试失败(典型 400)不能退化成裸协议错误:要保留「为输出空间抬过档」的事实。
func TestCompleteKeepsDiagnosisWhenRetryFails(t *testing.T) {
	boom := errors.New("HTTP 400")
	ll := &fakeLLM{
		replies:  []string{""},
		finishes: []sdk.FinishReason{sdk.FinishReasonLength},
		errs:     []error{nil, boom},
	}
	_, _, err := Complete(context.Background(), ll, newReq(400), 1, parseOne)
	if !errors.Is(err, boom) {
		t.Fatalf("应仍能 unwrap 到原错误: %v", err)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("从 400 抬到 %d", Ceiling)) {
		t.Fatalf("应写明从多少抬到多少,得: %v", err)
	}
	// 不得把抬前预算写成抬后值(旧写法拿 *req.MaxTokens 当「抬到的值」,恰好错一个位置)
	if strings.Contains(err.Error(), "抬到 400") {
		t.Fatalf("文案里的目标值写错了: %v", err)
	}
}

// 没抬档就不得谎称抬过:端点自报上限 ≤ 当前预算时 growBudget 主动不抬，两次请求预算相同。
func TestCompleteDoesNotClaimRaiseWhenNotRaised(t *testing.T) {
	boom := errors.New("HTTP 400")
	ll := &fakeLLM{
		replies:  []string{""},
		finishes: []sdk.FinishReason{sdk.FinishReasonLength},
		errs:     []error{nil, boom},
		cap:      400, // 自报上限就是当前预算 ⇒ 无可抬空间
	}
	_, _, err := Complete(context.Background(), ll, newReq(400), 1, parseOne)
	if err == nil {
		t.Fatal("应报错")
	}
	if strings.Contains(err.Error(), "抬到") {
		t.Fatalf("未抬档不得写「已抬到」: %v", err)
	}
	if !strings.Contains(err.Error(), "无可抬空间") {
		t.Fatalf("应说明方方向: %v", err)
	}
	if len(ll.toks) != 2 || ll.toks[0] != 400 || ll.toks[1] != 400 {
		t.Fatalf("两次预算应相同: %v", ll.toks)
	}
}

// 首次就失败(没抬过档)时不添那段噪声。
func TestCompleteFirstCallErrorStaysPlain(t *testing.T) {
	boom := errors.New("HTTP 401")
	ll := &fakeLLM{errs: []error{boom}}
	_, _, err := Complete(context.Background(), ll, newReq(400), 1, parseOne)
	if err == nil || strings.Contains(err.Error(), "输出预算") {
		t.Fatalf("首次失败应原样透传: %v", err)
	}
}

func TestTruncated(t *testing.T) {
	mk := func(content string, f sdk.FinishReason) *sdk.LLMResponse {
		return &sdk.LLMResponse{Message: sdk.LLMMessage{Content: content}, FinishReason: f}
	}
	if !Truncated(mk("{", sdk.FinishReasonLength)) {
		t.Fatal("length 就是被预算截断")
	}
	// 与 Short 的分工:正文为空但 stop 不是预算引起的,不该拿它去建议调配置键
	if Truncated(mk("", sdk.FinishReasonStop)) || Truncated(nil) {
		t.Fatal("stop / nil 不算截断")
	}
	if !Short(mk("", sdk.FinishReasonStop)) {
		t.Fatal("空正文仍应算输出空间不够(重试前抬档)")
	}
}

func TestShort(t *testing.T) {
	mk := func(content string, f sdk.FinishReason) *sdk.LLMResponse {
		return &sdk.LLMResponse{Message: sdk.LLMMessage{Content: content}, FinishReason: f}
	}
	if !Short(mk("", sdk.FinishReasonStop)) || !Short(mk("x", sdk.FinishReasonLength)) {
		t.Fatal("空正文 / length 都应判为输出空间不够")
	}
	if Short(mk("ok", sdk.FinishReasonStop)) || Short(nil) {
		t.Fatal("正常结束不应判为空间不够")
	}
}
