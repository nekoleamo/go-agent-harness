// 桌面端入口完备性契约(P7c):注册处声明的 DesktopEntry 必须与「能力矩阵」一致,
// 且非 command-only 的落点要真的有组件、真的走 api。
//
// 为什么需要它(而不是靠人工盘点):D12 盘点的教训是**端点差集 grep 会骗人**
// (前端模板字符串拼路径 ⇒ 19 条假阳性),而「看板已有 plan 卡」这类命名撞车又会让人
// 误判已覆盖。这道闸把三件事钉在代码里:① 能力矩阵(单一清单)② 注册处的声明
// (sdk.DesktopEntry)③ web-src 的落地物(组件文件 + api 调用)。三者任一脱节即红。
//
// 反向验证(本轮实跑过):删一条声明 ⇒ 红(矩阵有、注册面没有);删一个组件文件 ⇒ 红;
// 把某条 Kind 改成 command-only 却不写 Why ⇒ 红。
package tests

import (
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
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

// desktopMatrix 本轮能力矩阵(与 docs/CLIENT_STRATEGY.md 附表 A 逐行对应)。
// **加能力先加这一行**,否则注册处的声明会因「矩阵里没有」而红(漏表行即红)。
var desktopMatrix = []string{
	// A 类:本轮新增能力
	"tool-tier",
	"rolepack-import",
	"memory-library",
	"offload-fetch",
	// B 类:既有命令只有文本输出
	"context-breakdown",
	"cache-fingerprints",
	"usage-cross-session",
	"session-recap",
	"plan-progress",
	"todo-list",
	"websearch-diagnosis",
}

// desktopPending 已声明但组件尚未落地的能力(7d 交付后必须逐个从这个清单里删掉)。
// 这是一份**只减不增**的表:新增一个 Pending 等于承认「又开了一个口子」,评审要问为什么。
var desktopPending = []string{
	"tool-tier",
	"rolepack-import",
	"context-breakdown",
	"cache-fingerprints",
	"usage-cross-session",
	"session-recap",
	"plan-progress",
	"todo-list",
	"websearch-diagnosis",
}

// collectDesktopEntries 取注册面里所有 DesktopEntry(命令 + 工具),按能力去重。
func collectDesktopEntries(t *testing.T, c sdk.Ctx) map[string]sdk.DesktopEntry {
	t.Helper()
	out := map[string]sdk.DesktopEntry{}
	add := func(e sdk.DesktopEntry, from string) {
		if e.Kind == "" && e.Capability == "" {
			return // 零值 = 不是入口(纯模型侧工具),合规
		}
		if e.Capability == "" {
			t.Errorf("%s 声明了 Kind=%q 却没写 Capability", from, e.Kind)
			return
		}
		if prev, ok := out[e.Capability]; ok && prev != e {
			t.Errorf("能力 %q 被两处声明成了不同的落点:%+v vs %+v", e.Capability, prev, e)
		}
		out[e.Capability] = e
	}
	var cmds sdk.CommandRegistry
	if err := c.Inject("ctx.commands", &cmds); err == nil && cmds != nil {
		for _, spec := range cmds.List() {
			add(spec.Desktop, "/"+spec.Name)
		}
	}
	var tools sdk.ToolRegistry
	if err := c.Inject("ctx.tools", &tools); err != nil || tools == nil {
		t.Fatal("装配面没有 ctx.tools,用例无效")
	}
	cat, ok := tools.(sdk.ToolCatalogue)
	if !ok {
		t.Fatal("ctx.tools 应实现 sdk.ToolCatalogue(取全量注册面,含 deferred)")
	}
	for _, def := range cat.ListAll() {
		add(def.Desktop, def.Name)
	}
	return out
}

// TestDesktopEntryMatrixCoverage ① 注册面声明 == 能力矩阵(两个方向都查)。
func TestDesktopEntryMatrixCoverage(t *testing.T) {
	c := buildDesktopGuardCtx(t)
	got := collectDesktopEntries(t, c)

	want := map[string]bool{}
	for _, cap := range desktopMatrix {
		want[cap] = true
		if _, ok := got[cap]; !ok {
			t.Errorf("矩阵有 %q 但注册面没有任何 DesktopEntry 声明(漏声明)", cap)
		}
	}
	for cap := range got {
		if !want[cap] {
			t.Errorf("注册面声明了 %q 但矩阵里没有它(漏表行:先补 desktopMatrix 与 CLIENT_STRATEGY.md)", cap)
		}
	}
	if len(got) != len(desktopMatrix) {
		t.Errorf("声明数 %d ≠ 矩阵行数 %d", len(got), len(desktopMatrix))
	}
}

// TestDesktopEntryKindSemantics ② 三档语义:panel/view 要有 View;command-only 要写理由。
func TestDesktopEntryKindSemantics(t *testing.T) {
	c := buildDesktopGuardCtx(t)
	for cap, e := range collectDesktopEntries(t, c) {
		switch e.Kind {
		case sdk.DesktopPanel, sdk.DesktopView:
			if strings.TrimSpace(e.View) == "" {
				t.Errorf("%q 的 Kind=%s 但没写 View(组件名)", cap, e.Kind)
			}
			if e.Kind == sdk.DesktopPanel {
				// Section 可空(独立面板),但写了就必须是小写 id 形态
				if e.Section != "" && e.Section != strings.ToLower(e.Section) {
					t.Errorf("%q 的 Section=%q 应为小写 id", cap, e.Section)
				}
			}
		case sdk.DesktopCommandOnly:
			if strings.TrimSpace(e.Why) == "" {
				t.Errorf("%q 标了 command-only 却没说为什么(Why 为空)", cap)
			}
		default:
			t.Errorf("%q 的 Kind=%q 不在 panel/view/command-only 之内", cap, e.Kind)
		}
	}
}

// TestDesktopEntryComponentsExist ③ 非 command-only 且非 Pending 的能力:
// web-src 里必须有对应组件,且该组件真的走 api(不是个静态摆设)。
func TestDesktopEntryComponentsExist(t *testing.T) {
	c := buildDesktopGuardCtx(t)
	components := vueComponents(t)
	apiImport := regexp.MustCompile(`from\s+["'][^"']*/api["']`)
	for cap, e := range collectDesktopEntries(t, c) {
		if e.Kind == sdk.DesktopCommandOnly || e.Pending {
			continue
		}
		path, ok := components[e.View]
		if !ok {
			t.Errorf("%q 声明落点为 %s/%s,但 web-src/src/components 下没有 %s.vue", cap, e.Kind, e.View, e.View)
			continue
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("读 %s 失败: %v", path, err)
		}
		if !apiImport.Match(body) {
			t.Errorf("%s 没有 import 任何 */api —— 声明它是 %q 的落点,但它拿不到后端数据", e.View, cap)
		}
	}
}

// TestDesktopEntryPendingIsShrinkOnly ④ Pending 清单只减不增,且与实际声明严格相等。
//
// 为什么要这张表:否则「声明成 Pending」等于永久豁免 —— 7d 做完也没人记得回来翻牌。
func TestDesktopEntryPendingIsShrinkOnly(t *testing.T) {
	c := buildDesktopGuardCtx(t)
	got := map[string]bool{}
	for cap, e := range collectDesktopEntries(t, c) {
		if e.Pending {
			got[cap] = true
		}
	}
	want := map[string]bool{}
	for _, cap := range desktopPending {
		want[cap] = true
	}
	var missing, extra []string
	for cap := range got {
		if !want[cap] {
			extra = append(extra, cap)
		}
	}
	for cap := range want {
		if !got[cap] {
			missing = append(missing, cap)
		}
	}
	sort.Strings(extra)
	sort.Strings(missing)
	if len(extra) > 0 {
		t.Errorf("这些能力新标了 Pending(等于新开口子,评审要问为什么):%v", extra)
	}
	if len(missing) > 0 {
		t.Errorf("这些能力已不再是 Pending —— 请把它们从 desktopPending 删掉(组件已落地就该被 ③ 管起来):%v", missing)
	}
}

// vueComponents 扫 web-src/src/components,返回 组件名(不含扩展名)→ 绝对路径。
func vueComponents(t *testing.T) map[string]string {
	t.Helper()
	root := filepath.Join("..", "web-src", "src", "components")
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".vue") {
			return nil
		}
		name := strings.TrimSuffix(filepath.Base(path), ".vue")
		out[name] = path
		return nil
	})
	if err != nil {
		t.Fatalf("扫 %s 失败(工作目录须为仓库根的 tests/): %v", root, err)
	}
	if len(out) < 10 {
		t.Fatalf("组件扫描结果异常(%d 个),用例无效", len(out))
	}
	return out
}

// buildDesktopGuardCtx 装配命令面 + 工具面(含 deferred 与 offload),不跑回合。
//
// 刻意不复用 buildTierEnv:那个装配没有 host-commands / host-internal-commands,
// 而本用例的主战场正是命令面(9 条命令式能力全在 host-internal-commands)。
func buildDesktopGuardCtx(t *testing.T) sdk.Ctx {
	t.Helper()
	t.Setenv("GAH_HOME", retryHome(t))
	logger := slog.New(slog.DiscardHandler)
	c := ctx.New(logger, event.New(logger))
	reg := plugin.New()
	tree := config.NewTree()
	tree.Apply([]config.Entry{
		{ID: "host-session-log"}, {ID: "host-cwd-sessions"}, {ID: "host-llm"},
		{ID: "host-tools"}, {ID: "host-commands"}, {ID: "host-system-prompt"},
		{ID: "host-internal-commands"}, {ID: "host-tool-offload"},
		{ID: "llm-mock", Data: map[string]any{"script": []any{map[string]any{"text": "ok", "finish": "stop"}}}},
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
