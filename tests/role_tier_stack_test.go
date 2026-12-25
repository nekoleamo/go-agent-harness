// 分档 + 领域收窄的**叠加效果**(P2-2e)验收:拿**真实样板**(config/bundle-base.yaml 的
// host-tools 分档表)与**真实预置角色**(role.yaml 的 tools_exclude)装配,量模型每轮要付的
// 工具段字节。判据来自任务卡:财务角色叠加后 ≤ P0 基线的 30%(20277 B ⇒ 6083 B)。
//
// 为什么要这条端到端用例而不是只测 SetCore/SetDeferred:两个机制各自正确、叠在一起却
// 可能相互抵消(例如收窄清单写的是已被 defer 的名字 —— 那时"看起来配了"而实际一个字节都没省)。
package tests

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"

	baseb "github.com/nekoleamo/go-agent-harness/bundles/base"
	"github.com/nekoleamo/go-agent-harness/core/config"
	"github.com/nekoleamo/go-agent-harness/core/ctx"
	"github.com/nekoleamo/go-agent-harness/core/event"
	"github.com/nekoleamo/go-agent-harness/core/plugin"
	"github.com/nekoleamo/go-agent-harness/internal/roles"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// bundleBase 只解析用例要用的两个字段(entries[].id / data)。
type bundleBase struct {
	Entries []struct {
		ID   string         `yaml:"id"`
		Data map[string]any `yaml:"data"`
	} `yaml:"entries"`
}

// loadBundleData 读仓库样板里某个插件条目的 data。
func loadBundleData(t *testing.T, id string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "config", "bundle-base.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var b bundleBase
	if err := yaml.Unmarshal(raw, &b); err != nil {
		t.Fatalf("解析 bundle-base.yaml: %v", err)
	}
	for _, e := range b.Entries {
		if e.ID == id {
			return e.Data
		}
	}
	t.Fatalf("样板里没有 %s 条目", id)
	return nil
}

// buildStackEnv 用**样板里的分档表**装配一份带全套工具的宿主。
func buildStackEnv(t *testing.T) sdk.Ctx {
	t.Helper()
	t.Setenv("GAH_HOME", retryHome(t))
	logger := slog.New(slog.DiscardHandler)
	c := ctx.New(logger, event.New(logger))
	reg := plugin.New()
	tree := config.NewTree()
	tree.Apply([]config.Entry{
		{ID: "host-session-log"}, {ID: "host-llm"},
		{ID: "host-tools", Data: loadBundleData(t, "host-tools")},
		{ID: "host-system-prompt"}, {ID: "host-skills"}, {ID: "host-roles"},
		{ID: "llm-mock"}, {ID: "host-fanout"}, {ID: "host-docview"},
		{ID: "tool-shell"}, {ID: "tool-files"}, {ID: "tool-web"}, {ID: "tool-doc"},
		{ID: "tool-image"}, {ID: "tool-memory"}, {ID: "tool-ask"}, {ID: "tool-todo"},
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

// roleExcludes 读预置角色 role.yaml 里的 tools_exclude。
func roleExcludes(t *testing.T, id string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "internal", "embed", "seed", "roles", id, "role.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := roles.ParseDefinition(id, raw, false)
	if err != nil {
		t.Fatalf("%s 的 role.yaml 解析失败: %v", id, err)
	}
	return spec.ToolsExclude
}

// toolSchemaBytes 角色视角下模型可见工具集合的 JSON 字节数。
func toolSchemaBytes(t *testing.T, c sdk.Ctx, exclude []string) (int, []string) {
	t.Helper()
	var tools sdk.ToolRegistry
	if err := c.Inject("ctx.tools", &tools); err != nil {
		t.Fatal(err)
	}
	spec := &sdk.RoleSpec{ID: "x", ToolsExclude: exclude}
	var kept []sdk.ToolDefinition
	for _, d := range tools.List() {
		if sdk.ToolVisible(spec, d.Name) {
			kept = append(kept, d)
		}
	}
	blob, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(kept))
	for _, d := range kept {
		names = append(names, d.Name)
	}
	return len(blob), names
}

// TestDomainTierStacking 四个领域角色:收窄清单必须**真的**落在常驻工具上(否则是空配置),
// 且财务角色的工具段 ≤ P0 基线的 30%。
func TestDomainTierStacking(t *testing.T) {
	const p0Baseline = 20277
	c := buildStackEnv(t)

	// 先确认默认(分档后)的工具段已经明显小:分档表来自样板,不是测试自造
	defBytes, defNames := toolSchemaBytes(t, c, nil)
	if defBytes >= p0Baseline {
		t.Fatalf("分档后默认工具段 %d 字节,没有比基线 %d 小", defBytes, p0Baseline)
	}
	t.Logf("默认(分档后)常驻工具 %d 个 / %d 字节(基线 %d)", len(defNames), defBytes, p0Baseline)

	for _, id := range []string{"finance", "tech-writer", "office-admin", "coding-master"} {
		ex := roleExcludes(t, id)
		if len(ex) == 0 {
			t.Fatalf("%s 没有 tools_exclude:四领域收窄没落地", id)
		}
		got, names := toolSchemaBytes(t, c, ex)
		// 收窄必须真的减少字节 —— 若清单里的名字都在 deferred 里,这里会等于 defBytes,
		// 那就是"配了但什么也没省"的假配置。
		if got >= defBytes {
			t.Fatalf("%s 的 tools_exclude 没起作用(%d 字节 >= 默认 %d):清单里的名字可能已被分档"+
				"\n收窄清单:%v\n常驻工具:%v", id, got, defBytes, ex, names)
		}
		t.Logf("%s:排除 %v ⇒ 常驻 %d 个 / %d 字节(%.1f%% of P0)",
			id, ex, len(names), got, 100*float64(got)/p0Baseline)
		if id == "finance" {
			if limit := p0Baseline * 3 / 10; got > limit {
				t.Fatalf("财务角色叠加后工具段 %d 字节 > P0 基线的 30%%(%d)", got, limit)
			}
		}
	}
}
