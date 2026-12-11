package hosttools

// 按会话的工具可见性过滤(第一百一十六批)。
//
// 要钉的是**两处**:模型看到的清单(ListFor)与执行闸门(Execute) —— 只过 List 不够,
// 模型会把历史上下文里出现过的工具名再叫一次(既有纪律);两处都过才有意义。

import (
	"context"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

type fakeTool struct{ name string }

func (f fakeTool) Definition() sdk.ToolDefinition {
	return sdk.ToolDefinition{Name: f.name, Description: f.name}
}
func (f fakeTool) Execute(context.Context, string) (any, error) {
	return map[string]any{"ok": true}, nil
}

func names(defs []sdk.ToolDefinition) map[string]bool {
	out := map[string]bool{}
	for _, d := range defs {
		out[d.Name] = true
	}
	return out
}

func newRegistry(t *testing.T, toolNames ...string) *reg {
	t.Helper()
	r := &reg{}
	r.tools = map[string]sdk.Tool{}
	r.order = nil
	for _, n := range toolNames {
		r.tools[n] = fakeTool{name: n}
		r.order = append(r.order, n)
	}
	return r
}

func TestListForPerSession(t *testing.T) {
	r := newRegistry(t, "alpha", "beta")
	d := r.SetContextFilter(func(ctx context.Context, def sdk.ToolDefinition) bool {
		return sdk.SessionFromContext(ctx) != "ro" || def.Name != "beta"
	})
	defer d()

	all := names(r.ListFor(context.Background()))
	if len(all) != 2 {
		t.Fatalf("没带会话时该看到全部,得 %v", all)
	}
	ro := names(r.ListFor(sdk.WithSessionContext(context.Background(), "ro")))
	if ro["beta"] {
		t.Fatalf("会话 ro 的过滤应排除 beta,得 %v", ro)
	}
	if !ro["alpha"] {
		t.Fatalf("会话 ro 的其它工具不该被误伤:%v", ro)
	}
	rw := names(r.ListFor(sdk.WithSessionContext(context.Background(), "rw")))
	if len(rw) != 2 {
		t.Fatalf("会话 rw 没设限制,该看到全部:%v", rw)
	}
}

func TestExecuteRejectsSessionFilteredTool(t *testing.T) {
	r := newRegistry(t, "alpha", "beta")
	d := r.SetContextFilter(func(ctx context.Context, def sdk.ToolDefinition) bool {
		return sdk.SessionFromContext(ctx) != "ro" || def.Name != "beta"
	})
	defer d()

	// 会话 ro 调 beta → 被拒,且要说清是"本会话未授权"而不是"工具不存在"
	res, err := r.Execute(sdk.WithSessionContext(context.Background(), "ro"), "beta", "{}")
	if err != nil {
		t.Fatalf("被排除的工具应返回结果里的错误,不是调用错误: %v", err)
	}
	if res.Error == "" {
		t.Fatal("本会话未授权的工具必须被拒")
	}
	// 别的会话:过滤不拦(往下走执行路径 —— 裸注册表没有总线/沙箱,到那一步会走
	// "无沙箱"分支,这里只验证**没有在过滤这一步被拒**)。
	if res2, err := r.Execute(sdk.WithSessionContext(context.Background(), "rw"), "beta", "{}"); err != nil {
		t.Fatalf("别的会话不该在过滤这一步出错: %v", err)
	} else if strings.Contains(res2.Error, "本会话") {
		t.Fatalf("别的会话不该被判未授权:%+v", res2)
	}
}

// TestListForAppliesTier 按会话过滤的入口必须**同时**应用分档(按需工具未激活不进 schema)。
//
// 这是 2026-12-11 审查逮到的真缺陷:ListFor 的分支漏了 tier 跳过,于是**只要装了会话级
// 过滤器**(角色 tools_exclude 就是),19 个按需工具的 schema 就全量回来 —— P1 的分档收益
// 当场消失,而两条路径各自的用例都是绿的。
//
// 反向验证(做过):把 ListFor 里的 skipLocked 换回"只查 filter" ⇒ 本条红。
func TestListForAppliesTier(t *testing.T) {
	r := newRegistry(t, "read", "shell", "rare")
	r.mu.Lock()
	if r.tier == nil {
		r.tier = map[string]sdk.ToolTier{}
	}
	if r.activated == nil {
		r.activated = map[string]bool{}
	}
	r.tier["rare"] = sdk.TierDeferred // 未激活的按需工具
	r.mu.Unlock()

	// 没有会话过滤器时:两个入口都不含按需工具
	if names(r.List())["rare"] {
		t.Fatal("List 不该含未激活的按需工具")
	}
	// 装一个"全都可见"的过滤器(模拟角色 tools_exclude 的场景)
	dis := r.SetContextFilter(func(context.Context, sdk.ToolDefinition) bool { return true })
	defer dis()

	for _, got := range [][]sdk.ToolDefinition{r.List(), r.ListFor(context.Background())} {
		n := names(got)
		if n["rare"] {
			t.Fatalf("按需工具未激活不该进 schema(装了过滤器也不行): %v", n)
		}
		if !n["read"] || !n["shell"] {
			t.Fatalf("普通工具应仍在: %v", n)
		}
	}
	// 激活之后两个入口都要出现(激活就是真注册,不是换名字)
	r.mu.Lock()
	r.activated["rare"] = true
	r.mu.Unlock()
	if !names(r.ListFor(context.Background()))["rare"] {
		t.Fatal("激活后 ListFor 应含该工具")
	}
}
