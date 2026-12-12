package hosttooloffload

// 分流插件的测试(第一百六十五批)。
//
// 钉三件会悄悄错的事:
//  ① 超预算时原文进 Data、Content 变瘦 —— 而**小结果一个字节都不许动**;
//  ② data.limit=0 真的关掉(不订阅);
//  ③ skip_tools / 工具自带 Data 时**不重复分流**(尊重工具自己的判断);
// 外加配置写错必须显式报错(预算写错会让分流静默失效),预算过小同样必须报错
// (把结果切成碎片 = 让模型去猜被省略的部分)。

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/core/ctx"
	"github.com/nekoleamo/go-agent-harness/core/event"
	"github.com/nekoleamo/go-agent-harness/plugins/host/host-tools"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

func newCtx(t *testing.T) sdk.Ctx {
	t.Helper()
	t.Setenv("GAH_HOME", t.TempDir())
	logger := slog.New(slog.DiscardHandler)
	return ctx.New(logger, event.New(logger))
}

// emit 走真实总线(waterfall),返回被改写后的结果。
func emit(t *testing.T, c sdk.Ctx, tool, content string) *sdk.ToolResult {
	t.Helper()
	res := &sdk.ToolResult{Content: content}
	callCtx := sdk.WithToolName(t.Context(), tool)
	if _, err := c.Emit(callCtx, "tools/post-execute", res, sdk.Waterfall); err != nil {
		t.Fatalf("post-execute 返回错误: %v", err)
	}
	return res
}

// TestOffloadsOversizedResult 超预算 ⇒ Content 变瘦、Data 是完整原文、且瘦身版**明说**省略了多少。
func TestOffloadsOversizedResult(t *testing.T) {
	c := newCtx(t)
	if _, err := (&Plugin{}).Start(c, &sdk.Manifest{Data: map[string]any{"limit": minLimit}}); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", 5000)
	res := emit(t, c, "shell", big)
	if res.Data != big {
		t.Fatal("Data 必须是完整原文")
	}
	if res.Content == big {
		t.Fatal("Content 应该被瘦身")
	}
	if len([]rune(res.Content)) > minLimit {
		t.Fatalf("瘦身后 %d 字符,超预算", len([]rune(res.Content)))
	}
	if !strings.Contains(res.Content, "省略") {
		t.Fatalf("必须明说省略(不静默截断): %q", res.Content)
	}
}

// TestUnderBudgetUntouched 不超预算 ⇒ Data 保持空、Content 逐字不变。
//
// 反向验证过:把 Split 的 `orig <= limit` 早退删掉(改成永远走裁剪路径)⇒ 本用例红。
func TestUnderBudgetUntouched(t *testing.T) {
	c := newCtx(t)
	if _, err := (&Plugin{}).Start(c, &sdk.Manifest{Data: map[string]any{"limit": minLimit}}); err != nil {
		t.Fatal(err)
	}
	small := `{"output":"ok"}`
	res := emit(t, c, "shell", small)
	if res.Data != "" {
		t.Fatalf("小结果不该存两份: Data=%q", res.Data)
	}
	if res.Content != small {
		t.Fatalf("小结果被改动: %q", res.Content)
	}
}

// TestLimitZeroDisables data.limit=0 ⇒ 完全关闭(不订阅、不碰结果)。
func TestLimitZeroDisables(t *testing.T) {
	c := newCtx(t)
	if _, err := (&Plugin{}).Start(c, &sdk.Manifest{Data: map[string]any{"limit": 0}}); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("y", 5000)
	res := emit(t, c, "shell", big)
	if res.Data != "" || res.Content != big {
		t.Fatal("limit=0 时不该分流")
	}
}

// TestSkipTools 豁免清单里的工具不碰。
func TestSkipTools(t *testing.T) {
	c := newCtx(t)
	m := &sdk.Manifest{Data: map[string]any{"limit": minLimit, "skip_tools": []any{"file_read"}}}
	if _, err := (&Plugin{}).Start(c, m); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("z", 5000)
	if res := emit(t, c, "file_read", big); res.Data != "" || res.Content != big {
		t.Fatal("豁免工具不该被分流")
	}
	if res := emit(t, c, "shell", big); res.Data == "" {
		t.Fatal("未豁免的工具该被分流")
	}
}

// TestToolProvidedDataWins 工具自己带了 Data(它更懂自己的数据)⇒ 宿主不再覆盖。
func TestToolProvidedDataWins(t *testing.T) {
	c := newCtx(t)
	if _, err := (&Plugin{}).Start(c, &sdk.Manifest{Data: map[string]any{"limit": minLimit}}); err != nil {
		t.Fatal(err)
	}
	res := &sdk.ToolResult{Content: "已摘要", Data: strings.Repeat("w", 5000)}
	if _, err := c.Emit(t.Context(), "tools/post-execute", res, sdk.Waterfall); err != nil {
		t.Fatal(err)
	}
	if res.Content != "已摘要" {
		t.Fatalf("工具自己的分流被宿主覆盖: %q", res.Content)
	}
}

// TestBadConfigFailsLoudly 配置类型写错 ⇒ Start 报错(不静默失效)。
func TestBadConfigFailsLoudly(t *testing.T) {
	c := newCtx(t)
	for _, tc := range []map[string]any{
		{"limit": "20000"},
		{"skip_tools": "shell"},
		{"skip_tools": []any{1}},
	} {
		if _, err := (&Plugin{}).Start(c, &sdk.Manifest{Data: tc}); err == nil {
			t.Fatalf("配置 %v 应报错", tc)
		}
	}
}

// TestLimitBelowFloorFailsLoudly 预算低于下限 ⇒ Start 报错,且文案给出两条合法选择。
//
// 为什么要报错而不是抬到下限:静默改用户设的数等于静默改意图;而 0 已经是「关闭」的
// 逃逸口,文案直接写出来,用户不需要读源码就知道该改哪个数。
// 反向验证过:把 parseConfig 里的下限判断整段删掉 ⇒ 本用例红。
func TestLimitBelowFloorFailsLoudly(t *testing.T) {
	c := newCtx(t)
	for _, n := range []int{1, 500, minLimit - 1} {
		_, err := (&Plugin{}).Start(c, &sdk.Manifest{Data: map[string]any{"limit": n}})
		if err == nil {
			t.Fatalf("limit=%d 低于下限 %d,应报错", n, minLimit)
		}
		msg := err.Error()
		if !strings.Contains(msg, "0(") || !strings.Contains(msg, fmt.Sprint(minLimit)) {
			t.Fatalf("报错必须给出两条合法选择(0 关闭 / >= %d): %q", minLimit, msg)
		}
	}
	// 边界:正好等于下限与 0 都必须放行
	for _, n := range []int{minLimit, 0} {
		if _, err := (&Plugin{}).Start(c, &sdk.Manifest{Data: map[string]any{"limit": n}}); err != nil {
			t.Fatalf("limit=%d 应放行: %v", n, err)
		}
	}
}

// TestDefaultLimit 缺省配置也能起来,且缺省预算就是 20000(不是 0 = 意外关闭)。
func TestDefaultLimit(t *testing.T) {
	c := newCtx(t)
	if _, err := (&Plugin{}).Start(c, &sdk.Manifest{}); err != nil {
		t.Fatal(err)
	}
	if res := emit(t, c, "shell", strings.Repeat("a", defaultLimit-10)); res.Data != "" {
		t.Fatal("未超缺省预算不该分流")
	}
	if res := emit(t, c, "shell", strings.Repeat("a", defaultLimit+10)); res.Data == "" {
		t.Fatal("超缺省预算应分流")
	}
}

// TestResultPageTakesBackBytes 端到端:大结果被瘦身 → 原文落盘 → 按 offload_id 分页取回,
// 拼接结果与工具原始输出**逐字节一致**。
//
// 反向验证:把订阅里的 store.Save 去掉(不落盘)⇒ 本用例红(取不到原文)。
func TestResultPageTakesBackBytes(t *testing.T) {
	c := newCtxWithTools(t)
	if _, err := (&Plugin{}).Start(c, &sdk.Manifest{Data: map[string]any{"limit": minLimit}}); err != nil {
		t.Fatal(err)
	}
	var tools sdk.ToolRegistry
	if err := c.Inject("ctx.tools", &tools); err != nil {
		t.Fatal(err)
	}
	orig := strings.Repeat("甲乙丙abc🙂\n", 800) // 远超 4000 字符预算
	res := emit(t, c, "shell", orig)
	if res.OffloadID == "" {
		t.Fatal("超预算结果应带 offload_id(原文已落盘可取回)")
	}
	if !strings.Contains(res.Content, res.OffloadID) {
		t.Fatalf("瘦身内容里应写明 offload_id:%s", res.Content)
	}
	var sb strings.Builder
	off := 0
	for i := 0; i < 50; i++ {
		out, err := tools.Execute(t.Context(), "tool_result_page",
			`{"offload_id":"`+res.OffloadID+`","offset":`+itoa(off)+`,"limit":3000}`)
		if err != nil || out.Error != "" {
			t.Fatalf("取回失败:%v %+v", err, out)
		}
		var page struct {
			Content    string `json:"content"`
			NextOffset int    `json:"next_offset"`
			More       bool   `json:"more"`
		}
		if err := json.Unmarshal([]byte(out.Content), &page); err != nil {
			t.Fatalf("回执不是 JSON:%v\n%s", err, out.Content)
		}
		sb.WriteString(page.Content)
		if !page.More {
			break
		}
		off = page.NextOffset
	}
	if got := sb.String(); got != orig {
		t.Fatalf("取回内容与原始输出不一致(len %d vs %d)", len(got), len(orig))
	}
}

// TestResultPageErrors 缺 id / 形态非法 / 已超期:都给可操作回执或硬错,不 panic、不静默。
func TestResultPageErrors(t *testing.T) {
	c := newCtxWithTools(t)
	if _, err := (&Plugin{}).Start(c, &sdk.Manifest{Data: map[string]any{"limit": minLimit}}); err != nil {
		t.Fatal(err)
	}
	var tools sdk.ToolRegistry
	if err := c.Inject("ctx.tools", &tools); err != nil {
		t.Fatal(err)
	}
	if res, err := tools.Execute(t.Context(), "tool_result_page", `{}`); err == nil &&
		!strings.Contains(res.Error, "缺 offload_id") {
		t.Fatalf("缺 id 应报错:%+v", res)
	}
	res, err := tools.Execute(t.Context(), "tool_result_page", `{"offload_id":"nope"}`)
	if err != nil || !strings.Contains(res.Content, "形态非法") {
		t.Fatalf("非法 id 应给可操作回执:%+v %v", res, err)
	}
	res, err = tools.Execute(t.Context(), "tool_result_page", `{"offload_id":"`+strings.Repeat("f", 64)+`"}`)
	if err != nil || !strings.Contains(res.Content, "取不到") {
		t.Fatalf("不存在的 id 应给可操作回执:%+v %v", res, err)
	}
}

// TestOffloadConfigCaps data.cache_max_bytes / cache_retain_days 落到缓存上(0 = 默认)。
func TestOffloadConfigCaps(t *testing.T) {
	c := newCtxWithTools(t)
	if _, err := (&Plugin{}).Start(c, &sdk.Manifest{Data: map[string]any{
		"limit": minLimit, "cache_max_bytes": 1024, "cache_retain_days": 1,
	}}); err != nil {
		t.Fatal(err)
	}
	res := emit(t, c, "shell", strings.Repeat("x", 5000))
	if res.OffloadID != "" {
		t.Fatal("超 cache_max_bytes 不该落盘")
	}
	if !strings.Contains(res.Content, "cache_note") {
		t.Fatalf("没落盘要如实说明:%s", res.Content)
	}
	// 配置类型写错 = 显式报错(不静默用默认值)
	if _, err := (&Plugin{}).Start(newCtx(t), &sdk.Manifest{Data: map[string]any{
		"limit": minLimit, "cache_retain_days": "7d",
	}}); err == nil {
		t.Fatal("cache_retain_days 类型错应报错")
	}
}

// TestResultPageToolExempt 取回工具自己的结果不再被分流。
// 自引用的代价是双向的:页本身被截断(模型永远拼不齐原文)+ 每次取回多写一份缓存。
//
// 反向验证:去掉 hook 里的 `name == resultPageToolName` 豁免 ⇒ 本用例红。
func TestResultPageToolExempt(t *testing.T) {
	c := newCtx(t)
	if _, err := (&Plugin{}).Start(c, &sdk.Manifest{Data: map[string]any{"limit": minLimit}}); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("z", minLimit*2)
	res := emit(t, c, resultPageToolName, big)
	if res.Data != "" || res.Content != big {
		t.Fatalf("取回工具的结果不该被二次分流(Data %d 字节、内容被改=%v)", len(res.Data), res.Content != big)
	}
}

// TestResultPageLimitDerivedFromBudget 单页上限跟分流预算走(= 预算 3/4),不取满预算。
// 取满时一页外面的 JSON 封装({content,offset,more,next_offset} + 换行转义)就超过预算,
// 于是又被判超预算、再次落盘并换掉 offload_id —— 模型拿到的“一页”永远缺尾巴。
func TestResultPageLimitDerivedFromBudget(t *testing.T) {
	c := newCtxWithTools(t)
	if _, err := (&Plugin{}).Start(c, &sdk.Manifest{Data: map[string]any{"limit": minLimit}}); err != nil {
		t.Fatal(err)
	}
	var tools sdk.ToolRegistry
	if err := c.Inject("ctx.tools", &tools); err != nil {
		t.Fatal(err)
	}
	// 用 ASCII:字符数 == 字节数,断言不必换算
	orig := strings.Repeat("a", minLimit*4)
	res := emit(t, c, "shell", orig)
	if res.OffloadID == "" {
		t.Fatal("大结果应落盘可取回")
	}
	out, err := tools.Execute(t.Context(), resultPageToolName,
		`{"offload_id":"`+res.OffloadID+`","limit":100000}`)
	if err != nil || out.Error != "" {
		t.Fatalf("取回失败:%v %+v", err, out)
	}
	want := pageSize(minLimit)
	if want >= minLimit {
		t.Fatalf("单页上限 %d 必须明显小于分流预算 %d", want, minLimit)
	}
	var page struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(out.Content), &page); err != nil {
		t.Fatalf("回执不是 JSON:%v", err)
	}
	if len(page.Content) != want {
		t.Fatalf("超上限请求应clamp到 %d 字符,got %d", want, len(page.Content))
	}
	if len(out.Content) > minLimit {
		t.Fatalf("一页连同 JSON 封装 %d 字符,仍超预算 %d(模型拿到的页会被二次分流)", len(out.Content), minLimit)
	}
}

// TestSaveFailureNotSilent 写入失败(不是"太大"那种显式情况)必须如实写进内容 + 留日志。
// 注入法:把 $GAH_HOME/cache 占成普通文件 ⇒ 建目录报 ENOTDIR。
//
// 反向验证:去掉 switch 的 default 分支(只留 ErrTooLarge)⇒ 内容里既无 cache_note 也无日志。
func TestSaveFailureNotSilent(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	var buf strings.Builder
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	c := ctx.New(logger, event.New(logger))
	if err := os.WriteFile(filepath.Join(sdk.Home(), "cache"), []byte("占位"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Plugin{}).Start(c, &sdk.Manifest{Data: map[string]any{"limit": minLimit}}); err != nil {
		t.Fatal(err)
	}
	res := emit(t, c, "shell", strings.Repeat("q", minLimit*2))
	if res.OffloadID != "" {
		t.Fatal("写盘失败不该宣布可取回")
	}
	if !strings.Contains(res.Content, "cache_note") || !strings.Contains(res.Content, "缓存写入失败") {
		t.Fatalf("写盘失败要如实说明(不静默):%s", res.Content)
	}
	if !strings.Contains(buf.String(), "原文落盘失败") {
		t.Fatalf("写盘失败要留 warn 日志:%s", buf.String())
	}
}

// TestNoPageToolDoesNotPromiseRetrieval ctx.tools 未装配时取回工具注册不上,
// 那就不能对模型/界面宣布 "可按 offload_id 取回" —— 否则模型会去调一个不存在的工具。
//
// 反向验证:把 havePageTool 判定去掉(回到无条件写 offload_id)⇒ 本用例红。
func TestNoPageToolDoesNotPromiseRetrieval(t *testing.T) {
	// 裸 ctx(不装 host-tools):没有 ctx.tools
	c := newCtx(t)
	if _, err := (&Plugin{}).Start(c, &sdk.Manifest{Data: map[string]any{"limit": minLimit}}); err != nil {
		t.Fatal(err)
	}
	res := emit(t, c, "shell", strings.Repeat("w", minLimit*2))
	if res.OffloadID != "" {
		t.Fatalf("没有取回工具就不该写 offload_id: %q", res.OffloadID)
	}
	if strings.Contains(res.Content, "page_hint") || strings.Contains(res.Content, "tool_result_page") {
		t.Fatalf("内容里不该宣传取回路径: %s", res.Content)
	}
	if !strings.Contains(res.Content, "未装配取回工具") {
		t.Fatalf("要如实说没取回入口: %s", res.Content)
	}
	// 对照组:装了 host-tools 就该照旧宣布可取回
	c2 := newCtxWithTools(t)
	if _, err := (&Plugin{}).Start(c2, &sdk.Manifest{Data: map[string]any{"limit": minLimit}}); err != nil {
		t.Fatal(err)
	}
	if res2 := emit(t, c2, "shell", strings.Repeat("w", minLimit*2)); res2.OffloadID == "" {
		t.Fatal("装了取回工具时应宣布可取回")
	}
}

// TestRetainDaysOverflowGuard cache_retain_days 超过上限要显式拒绝:
// 再大时间乘法会溢出成负数,而负值在 store 里等价于"没配" ⇒ 静默回落 7 天。
func TestRetainDaysOverflowGuard(t *testing.T) {
	if _, err := (&Plugin{}).Start(newCtx(t), &sdk.Manifest{Data: map[string]any{
		"limit": minLimit, "cache_retain_days": maxRetainDays + 1,
	}}); err == nil || !strings.Contains(err.Error(), "太大") {
		t.Fatalf("超上限应报错: %v", err)
	}
	// 恰好在上限上要能通过(不至于把合法配置也拒了)
	if _, err := (&Plugin{}).Start(newCtx(t), &sdk.Manifest{Data: map[string]any{
		"limit": minLimit, "cache_retain_days": maxRetainDays,
	}}); err != nil {
		t.Fatalf("等于上限应放行: %v", err)
	}
}

func itoa(n int) string { return fmt.Sprint(n) }

// newCtxWithTools 装一份真实 host-tools(取回工具要注册进 ctx.tools)。
func newCtxWithTools(t *testing.T) sdk.Ctx {
	t.Helper()
	c := newCtx(t)
	if _, err := (&hosttools.Plugin{}).Start(c, &sdk.Manifest{}); err != nil {
		t.Fatalf("host-tools Start: %v", err)
	}
	return c
}
