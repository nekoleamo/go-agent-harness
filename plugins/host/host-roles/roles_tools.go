// 角色只读工具:模型可自查角色,但**没有**任何写工具(见包注释的安全边界)。
package hostroles

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nekoleamo/go-agent-harness/internal/roles"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// listRoles 工具:列出角色与当前角色。
type listRoles struct {
	svc *Service
}

func (t *listRoles) Definition() sdk.ToolDefinition {
	return sdk.ToolDefinition{
		Name:        "list_roles",
		Description: "列出可用的角色(人设+工作规则+技能挂载)与当前角色。角色由用户在 /role 或设置面板切换,你不能自行切换。",
		InputSchema: map[string]any{"type": "object"},
		// 无路径参数:显式声明,免被宿主按参数名/值推断误判为路径调用。
		PathParamsDeclared: true,
	}
}

func (t *listRoles) Execute(ctx context.Context, args string) (any, error) {
	cur := t.svc.Current()
	items := []map[string]any{}
	for _, spec := range t.svc.List() {
		items = append(items, map[string]any{
			"id": spec.ID, "name": spec.Name, "description": spec.Description,
			"current": spec.ID == cur,
		})
	}
	out := map[string]any{"current": cur, "roles": items}
	if len(t.svc.Problems()) > 0 {
		bad := make([]string, 0, len(t.svc.Problems()))
		for _, pb := range t.svc.Problems() {
			bad = append(bad, pb.ID+": "+pb.Err)
		}
		out["unreadable"] = bad
	}
	return out, nil
}

// readRole 工具:读一个角色的完整定义(身份句 + 工作规则 + 技能挂载)。
type readRole struct {
	svc *Service
}

func (t *readRole) Definition() sdk.ToolDefinition {
	return sdk.ToolDefinition{
		Name:        "read_role",
		Description: "读取一个角色的完整设定(身份句、工作规则正文、技能挂载)。不给 id 时读当前角色。只读。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id": map[string]any{"type": "string", "description": "角色 ID(缺省 = 当前角色)"},
			},
		},
		PathParamsDeclared: true, // id 是角色标识,不是文件路径
	}
}

func (t *readRole) Execute(ctx context.Context, args string) (any, error) {
	var a struct {
		ID string `json:"id"`
	}
	if strings.TrimSpace(args) != "" {
		if err := json.Unmarshal([]byte(args), &a); err != nil {
			return nil, fmt.Errorf("read_role: args: %w", err)
		}
	}
	id := strings.TrimSpace(a.ID)
	if id == "" {
		id = t.svc.Current()
		if id == "" {
			return map[string]any{"error": "当前未启用角色(可用 list_roles 查看有哪些角色)"}, nil
		}
	}
	spec, ok := t.svc.Get(id)
	if !ok {
		return map[string]any{"error": "角色不存在: " + id}, nil
	}
	return map[string]any{
		"id": spec.ID, "name": spec.Name, "description": spec.Description,
		"identity": spec.Identity, "rules": spec.AGENTS,
		"skills": spec.EffectiveSkills, "private_skills": spec.OwnSkills,
		// 领域包的两类随包数据:只给清单(模板给路径,配方给名字 —— 正文走 read_recipe/文件工具)
		"templates": templateRefs(spec), "recipes": spec.Recipes,
		"exclude_global_instructions": spec.ExcludeGlobal,
		"rules_path":                  roles.AgentsPath(spec.ID),
		"current":                     t.svc.Current() == spec.ID,
	}, nil
}

// templateRefs 模板清单(名字 + 绝对路径 + 字节数):模板多半是二进制,给路径让文件工具去读,
// 不把内容塞进工具回执。
func templateRefs(spec sdk.RoleSpec) []map[string]any {
	out := make([]map[string]any, 0, len(spec.Templates))
	for _, name := range spec.Templates {
		item := map[string]any{"name": name, "path": filepath.Join(roles.TemplatesPath(spec.ID), name)}
		if fi, err := os.Stat(item["path"].(string)); err == nil {
			item["bytes"] = fi.Size()
		}
		out = append(out, item)
	}
	return out
}

// readRecipe 工具:按名读一段 Starlark 配方全文(只读;执行仍走 workflow 工具)。
//
// 为什么不给"直接跑这个配方"的工具:配方是**编排**(里面会调工具、可能写盘),跑它必须
// 经过 workflow 工具的沙箱与审批链路。给它开一个"从角色目录直接执行"的旁路,等于绕过那条链。
type readRecipe struct {
	svc *Service
}

func (t *readRecipe) Definition() sdk.ToolDefinition {
	return sdk.ToolDefinition{
		Name: "read_recipe",
		Description: "读取当前角色领域包里的一段 Starlark 配方全文(只读)。要先跑它,把正文交给 workflow 工具执行 —— " +
			"配方是编排,必须走 workflow 的沙箱与审批。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []any{"name"},
			"properties": map[string]any{
				"name": map[string]any{"type": "string", "description": "配方名(不带 .star;见 read_role 的 recipes)"},
				"id":   map[string]any{"type": "string", "description": "角色 ID(缺省 = 当前角色)"},
			},
		},
		PathParamsDeclared: true, // name/id 是标识,不是文件路径
	}
}

func (t *readRecipe) Execute(ctx context.Context, args string) (any, error) {
	var a struct {
		Name string `json:"name"`
		ID   string `json:"id"`
	}
	if err := json.Unmarshal([]byte(args), &a); err != nil {
		return nil, fmt.Errorf("read_recipe: args: %w", err)
	}
	if strings.TrimSpace(a.Name) == "" {
		return nil, fmt.Errorf("read_recipe: 缺 name")
	}
	id := strings.TrimSpace(a.ID)
	if id == "" {
		id = t.svc.Current()
		if id == "" {
			return map[string]any{"error": "当前未启用角色(可用 list_roles 查看有哪些角色)"}, nil
		}
	}
	if _, ok := t.svc.Get(id); !ok {
		return map[string]any{"error": "角色不存在: " + id}, nil
	}
	body, err := roles.ReadRecipe(id, a.Name)
	if err != nil {
		// 不存在/名字非法都给可操作的回执(不回空、不静默)
		return map[string]any{"error": "读不到配方 " + a.Name + ":" + err.Error() +
			"(可用 read_role 的 recipes 列表确认名字)"}, nil
	}
	return map[string]any{"role": id, "name": a.Name, "content": string(body)}, nil
}
