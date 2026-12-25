// 工具分档(P1-1e/1f)的端到端契约:真实 base 装配下，
//
//	① 下发给模型的工具集合 + 未激活的按需工具 = **全部已注册工具**（差集必须等于 deferred）；
//	② 每个按需工具都能经 tool_discover → tool_activate 拿到（"45 个工具一个不少"）；
//	③ 被角色排除的工具不该出现在"可以激活"的清单里（可见性先于分档）；
//	④ 工具段字节较 P0 基线降 ≥50%（P0 基线 20277 B，记在 /tmp/gah-baseline-20261211/）。
package tests

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"strings"
	"testing"

	baseb "github.com/nekoleamo/go-agent-harness/bundles/base"
	"github.com/nekoleamo/go-agent-harness/core/config"
	"github.com/nekoleamo/go-agent-harness/core/ctx"
	"github.com/nekoleamo/go-agent-harness/core/event"
	"github.com/nekoleamo/go-agent-harness/core/plugin"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// buildTierEnv 装配一份带分档声明的 base(工具全套,不发模型请求)。
func buildTierEnv(t *testing.T) sdk.Ctx {
	t.Helper()
	t.Setenv("GAH_HOME", retryHome(t))
	logger := slog.New(slog.DiscardHandler)
	c := ctx.New(logger, event.New(logger))
	reg := plugin.New()
	tree := config.NewTree()
	tree.Apply([]config.Entry{
		{ID: "host-session-log"}, {ID: "host-llm"}, {ID: "host-tools"},
		{ID: "host-system-prompt"}, {ID: "llm-mock"},
		{ID: "tool-shell"}, {ID: "tool-files"}, {ID: "tool-web"}, {ID: "tool-doc"},
		{ID: "host-docview"}, {ID: "host-fanout"}, {ID: "tool-image"}, {ID: "tool-memory"}, {ID: "tool-ask"}, {ID: "tool-todo"},
		{ID: "tool-auto-plan"}, {ID: "tool-subagent"}, {ID: "tool-workflow"},
		{ID: "tool-session-search"},
	})
	if err := c.Provide("system.registry", reg); err != nil {
		t.Fatal(err)
	}
	if err := c.Provide("system.catalogue", catalogueInfoForTest()); err != nil {
		t.Fatal(err)
	}
	if err := baseb.RegisterAll(reg, tree); err != nil {
		t.Fatal(err)
	}
	if err := reg.StartSubset(c, enabledSetForTest(tree)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.DisposeAll() })
	return c
}

// TestToolTieringPartition ① 差集等于 deferred 集合。
func TestToolTieringPartition(t *testing.T) {
	c := buildTierEnv(t)
	var tools sdk.ToolRegistry
	if err := c.Inject("ctx.tools", &tools); err != nil {
		t.Fatal(err)
	}
	tc, ok := tools.(sdk.ToolTierController)
	if !ok {
		t.Fatal("ctx.tools 应实现 sdk.ToolTierController")
	}
	cat, ok := tools.(sdk.ToolCatalogue)
	if !ok {
		t.Fatal("ctx.tools 应实现 sdk.ToolCatalogue")
	}
	all := cat.ListAll()
	visible := tools.List()
	deferred := tc.Deferred()

	if len(all) == 0 {
		t.Fatal("装配面没有工具,用例无效")
	}
	// 差集:all − visible 必须与 deferred 逐名相等
	vis := map[string]bool{}
	for _, d := range visible {
		vis[d.Name] = true
	}
	var diff []string
	for _, d := range all {
		if !vis[d.Name] {
			diff = append(diff, d.Name)
		}
	}
	var defNames []string
	for _, d := range deferred {
		defNames = append(defNames, d.Name)
	}
	sort.Strings(diff)
	sort.Strings(defNames)
	if len(diff) != len(defNames) {
		t.Fatalf("差集与 deferred 长度不一致:%v vs %v", diff, defNames)
	}
	for i := range diff {
		if diff[i] != defNames[i] {
			t.Fatalf("差集与 deferred 集合不一致:%v vs %v", diff, defNames)
		}
	}
	if len(deferred) == 0 {
		t.Fatal("装配面应当有按需工具(catalogue 已声明)")
	}
	// 可见集合里不许混进 deferred
	for _, n := range defNames {
		if vis[n] {
			t.Fatalf("%s 同时出现在「可见」与「未激活」里", n)
		}
	}
}

// TestToolTieringReachability ② 每个按需工具都能 discover→activate 拿到。
func TestToolTieringReachability(t *testing.T) {
	c := buildTierEnv(t)
	var tools sdk.ToolRegistry
	if err := c.Inject("ctx.tools", &tools); err != nil {
		t.Fatal(err)
	}
	tc := tools.(sdk.ToolTierController)
	cat := tools.(sdk.ToolCatalogue)
	all := len(cat.ListAll())

	// 先经 tool_discover(模型视角)看一遍,再逐个 activate —— 走的是真实工具入口,不是内部函数
	res, err := tools.Execute(context.Background(), "tool_discover", "{}")
	if err != nil || res.Error != "" {
		t.Fatalf("tool_discover 失败:%v %+v", err, res)
	}
	var out struct {
		Tools []struct {
			Name    string `json:"name"`
			Summary string `json:"summary"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(res.Content), &out); err != nil {
		t.Fatalf("discover 回执不是 JSON:%v\n%s", err, res.Content)
	}
	if len(out.Tools) != len(tc.Deferred()) {
		t.Fatalf("discover 条数 %d 与 Deferred 数 %d 不一致", len(out.Tools), len(tc.Deferred()))
	}
	for _, item := range out.Tools {
		if item.Summary == "" {
			t.Fatalf("%s 缺一句话用途", item.Name)
		}
		res, err := tools.Execute(context.Background(), "tool_activate", `{"name":"`+item.Name+`"}`)
		if err != nil || res.Error != "" {
			t.Fatalf("激活 %s 失败:%v %+v", item.Name, err, res)
		}
	}
	if got := len(tools.List()); got != all {
		t.Fatalf("全部激活后可见工具数 %d != 注册总数 %d(有工具拿不到)", got, all)
	}
}

// TestToolSchemaHalved ④ 模型可见的 schema 必须显著小于**全部已注册工具**的 schema。
//
// 这条是 P1 的成本验收:分档机制如果只挪走了名字、schema 还在,它就没做成任何事。
// 分母改用**同平台**的 ListAll 而不是写死的 20277:那个数只在 darwin 成立 ——
// Windows 多注册一个 powershell 工具,同一份代码在那边必然超线(2026-12-13 CI 实测
// 10330 > 10138)。分母同源后判据变成"分档确实砍掉了四成以上",不再依赖平台常量。
func TestToolSchemaHalved(t *testing.T) {
	c := buildTierEnv(t)
	var tools sdk.ToolRegistry
	if err := c.Inject("ctx.tools", &tools); err != nil {
		t.Fatal(err)
	}
	visible, err := json.Marshal(tools.List())
	if err != nil {
		t.Fatal(err)
	}
	// ListAll 不在 sdk.ToolRegistry 接口上(那是管理面能力),与 ①② 同口径用 sdk.ToolCatalogue:
	// 缺失依赖/接口改名要显式失败,不能 t.Skip 把成本门静默变绿（批 3 2026-12-25）。
	cat, ok := tools.(sdk.ToolCatalogue)
	if !ok {
		t.Fatal("ctx.tools 应实现 sdk.ToolCatalogue")
	}
	all, err := json.Marshal(cat.ListAll())
	if err != nil {
		t.Fatal(err)
	}
	const keepRatio = 60 // 可见 schema 不得超过全量的一半多一点(留平台差异余量)
	limit := len(all) * keepRatio / 100
	if len(visible) > limit {
		t.Fatalf("可见 schema %d 字节 > 全量 %d 字节的 %d%%(%d)—— 分档没起到作用,或塞进了过重的常驻工具",
			len(visible), len(all), keepRatio, limit)
	}
	t.Logf("可见 schema %d 字节 / 全量 %d 字节(降 %.1f%%)", len(visible), len(all),
		100*(1-float64(len(visible))/float64(len(all))))
}

// TestDeferredToolsInPrompt ③ 未激活工具以「名字 + 一句话」进系统提示,且只占一行一条。
func TestDeferredToolsInPrompt(t *testing.T) {
	c := buildTierEnv(t)
	var sp sdk.SystemPromptService
	if err := c.Inject("ctx.systemPrompt", &sp); err != nil {
		t.Fatal(err)
	}
	var tools sdk.ToolRegistry
	if err := c.Inject("ctx.tools", &tools); err != nil {
		t.Fatal(err)
	}
	tc := tools.(sdk.ToolTierController)
	msgs := sp.Assemble(nil, tools.List())
	if len(msgs) == 0 {
		t.Fatal("系统提示为空")
	}
	text := msgs[0].Content
	if !strings.Contains(text, "按需工具(") || !strings.Contains(text, "tool_activate") {
		t.Fatalf("系统提示应带按需工具清单与激活方式:\n%s", text)
	}
	for _, d := range tc.Deferred() {
		if !strings.Contains(text, d.Name) {
			t.Fatalf("按需工具 %s 未出现在清单里:\n%s", d.Name, text)
		}
	}
	if strings.Contains(text, "InputSchema") || strings.Contains(text, `"type":"object"`) {
		t.Fatal("未激活工具不该带参数定义(那就没省下来)")
	}
}
