// 本文件:provider 命令族(增删改查、切换、模型选择)。

package hostintcmd

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/nekoleamo/go-agent-harness/internal/providerfile"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

func (h *Host) cmdProvider(args []string) (string, error) {
	if len(args) < 1 {
		return "", errString("/provider show|add|use|set|unset|remove|clear")
	}
	switch args[0] {
	case "show":
		return h.providerShow()
	case "add":
		return h.providerAdd(args[1:])
	case "use":
		return h.providerUse(args[1:])
	case "set":
		return h.providerSet(args[1:])
	case "unset":
		return h.providerUnset(args[1:])
	case "remove":
		return h.providerRemove(args[1:])
	case "clear":
		if err := providerfile.Clear(); err != nil {
			return "", errString("清除失败: " + err.Error())
		}
		llm, err := h.llm()
		if err != nil {
			return "", errString(err.Error())
		}
		if err := llm.ResetProvider(); err != nil {
			return "", errString("已删除 provider.yaml,但运行时复位失败: " + err.Error())
		}
		return "已清除全部 provider 并复位运行期(回退 env/样板)", nil
	default:
		return "", errString("/provider show|add|use|set|unset|remove|clear")
	}
}

// multiSvc 多 provider 服务断言(失败 = 显式错误,不静默回退旧单逻辑)。
func (h *Host) multiSvc() (sdk.MultiProviderService, error) {
	llm, err := h.llm()
	if err != nil {
		return nil, err
	}
	ms, ok := llm.(sdk.MultiProviderService)
	if !ok {
		return nil, errString("多 provider 不可用: LLM 服务未实现 MultiProviderService")
	}
	return ms, nil
}

// switchProvider 切换活跃 provider(端点+模型即切)。
func (h *Host) switchProvider(name string) error {
	ms, err := h.multiSvc()
	if err != nil {
		return err
	}
	return ms.SetActiveProvider(name)
}

func (h *Host) providerShow() (string, error) {
	ms, err := h.multiSvc()
	if err != nil {
		return "", err
	}
	ps := ms.Providers()
	if len(ps) == 0 {
		return "提供商: (可用 /provider add <baseUrl> <apiKey> [model] 配置 openai 兼容端点)", nil
	}
	var b strings.Builder
	for _, p := range ps {
		mark := " "
		if p.Active {
			mark = "★"
		}
		line := fmt.Sprintf("  %s %s | %s | 模型: %s | Key: %s",
			mark, p.Name, orDefault(p.BaseURL, "未配置端点"), orDefault(p.Model, "未设置"), maskKey(p.APIKey))
		// 自定义头**只报数量不报值**:头里可能混着凭据,打进会话记录(会进上下文、可能落盘)
		// 是不必要的暴露面;而只报数量已经足够回答「我配的头到底还在不在」。
		if n := len(p.Headers); n > 0 {
			line += fmt.Sprintf(" | 自定义头 %d 个", n)
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("  (切换: /provider use <name>;新增: /provider add <baseUrl> <apiKey> [model];编辑活跃: /provider set)")
	return "提供商: \n" + b.String(), nil
}

func (h *Host) providerAdd(args []string) (string, error) {
	if len(args) < 2 {
		return "", errString("/provider add <baseUrl> <apiKey> [model]\n示例: /provider add https://api.siliconflow.cn/v1 sk-xxxx deepseek-ai/DeepSeek-V3")
	}
	ms, err := h.multiSvc()
	if err != nil {
		return "", err
	}
	model := ""
	if len(args) > 2 {
		model = args[2]
	}
	if err := ms.AddProvider("", args[0], args[1], model); err != nil {
		return "", errString(err.Error())
	}
	name := providerfile.ShortNameOf(args[0])
	if providerfile.Active() == name {
		return "已添加并激活 provider " + name + "(" + args[0] + ")", nil
	}
	return "已添加 provider " + name + "(当前活跃保持 " + providerfile.Active() + ";切换: /provider use " + name + ")", nil
}

func (h *Host) providerUse(args []string) (string, error) {
	if len(args) < 1 {
		return "", errString("/provider use <name>(/provider show 查看名称)")
	}
	if err := h.switchProvider(args[0]); err != nil {
		return "", errString(err.Error())
	}
	return "已切换 → " + args[0] + " | 端点: " + orDefault(providerBaseOf(args[0]), "?"), nil
}

// providerBaseOf provider 端点(展示用;空 = 未知)。
func providerBaseOf(name string) string {
	f, err := providerfile.LoadFile()
	if err != nil {
		return ""
	}
	for _, p := range f.Providers {
		if p.Name == name {
			return p.BaseURL
		}
	}
	return ""
}

func (h *Host) providerSet(args []string) (string, error) {
	if len(args) < 2 {
		return "", errString("/provider set <baseUrl> <apiKey> [model]\n示例: /provider set https://api.siliconflow.cn/v1 sk-xxxx deepseek-ai/DeepSeek-V3")
	}
	name := providerfile.Active()
	model := ""
	if len(args) > 2 {
		model = args[2]
	}
	if name == "" {
		name = providerfile.ShortNameOf(args[0])
		if err := h.switchAddAsSet(name, args[0], args[1], model); err != nil {
			return "", errString(err.Error())
		}
	} else {
		if err := providerfile.SetFields(name, args[0], args[1], model); err != nil {
			return "", errString("持久化失败: " + err.Error())
		}
		if err := h.switchProvider(name); err != nil {
			return "", errString("已持久化,但运行期切换失败: " + err.Error())
		}
	}
	return "已更新活跃 provider " + name + "(" + orDefault(providerBaseOf(name), "?") + ")", nil
}

// switchAddAsSet 无 provider 时 set = 新建并激活(AddProvider 首条自动激活)。
func (h *Host) switchAddAsSet(name, base, key, model string) error {
	ms, err := h.multiSvc()
	if err != nil {
		return err
	}
	if err := ms.AddProvider(name, base, key, model); err != nil {
		return err
	}
	if providerfile.Active() == name {
		return nil
	}
	return h.switchProvider(name)
}

// providerRemove 删除单条 provider(provider.yaml 与运行期同步;删活跃顺延/删空回退)。
func (h *Host) providerRemove(args []string) (string, error) {
	if len(args) < 1 {
		return "", errString("/provider remove <名>(枚举现有;/provider show 查看)")
	}
	ms, err := h.multiSvc()
	if err != nil {
		return "", errString(err.Error())
	}
	name := args[0]
	oldActive := providerfile.Active()
	if err := ms.RemoveProvider(name); err != nil {
		return "", errString(err.Error())
	}
	switch newActive := providerfile.Active(); {
	case newActive == "":
		return "已删除 " + name + "(已是最后一个,运行期回退 env/样板)", nil
	case newActive != oldActive:
		return "已删除 " + name + ",活跃已顺延为 " + newActive, nil
	default:
		return "已删除 " + name + "(非活跃,运行期未变)", nil
	}
}

func (h *Host) providerUnset(args []string) (string, error) {
	if len(args) < 1 {
		return "", errString("/provider unset base_url|api_key|model")
	}
	oldActive := providerfile.Active()
	if err := providerfile.Unset(args[0]); err != nil {
		return "", errString(err.Error())
	}
	llm, err := h.llm()
	if err != nil {
		return "", errString("已删除持久化项,但运行时服务缺失: " + err.Error())
	}
	if err := llm.UnsetProvider(args[0]); err != nil {
		return "", errString("已删除持久化项,但运行时回退失败: " + err.Error())
	}
	newActive := providerfile.Active()
	if newActive != "" && newActive != oldActive {
		if err := h.switchProvider(newActive); err != nil {
			return "", errString("活跃已重置为 " + newActive + ",但运行期切换失败: " + err.Error())
		}
	}
	return "已删除 " + args[0] + "(持久化与运行期均已回退)", nil
}

// providerLevel2 /provider 二级:use/remove → 枚举现有 provider 名;unset → 字段枚举。
func (h *Host) providerLevel2(picked []string) []sdk.Option {
	if len(picked) < 2 {
		return nil
	}
	switch picked[1] {
	case "use", "remove":
		f, err := providerfile.LoadFile()
		if err != nil {
			return nil
		}
		opts := make([]sdk.Option, 0, len(f.Providers))
		for _, p := range f.Providers {
			opts = append(opts, sdk.Option{Value: p.Name, Desc: p.BaseURL})
		}
		return opts
	case "unset":
		return []sdk.Option{{Value: "base_url", Desc: "删除端点,回退 env/样板"}, {Value: "api_key", Desc: "删除凭据,回退 env"}, {Value: "model", Desc: "删除模型,回退默认"}}
	}
	return nil
}

// providerFree2 /provider 二级自由参数:add/set → baseUrl/apiKey/model?。
func (h *Host) providerFree2(picked []string) []string {
	if len(picked) < 2 {
		return nil
	}
	switch picked[1] {
	case "add", "set":
		return []string{"baseUrl", "apiKey", "model?"}
	}
	return nil
}

// modelOptions 动态模型枚举:聚合所有 provider 端点模型,选项携带来源
// (Value=provider|model;选中后 /model Run 解析并自动切所属 provider)。
//
// 排序与描述**全部委托 sdk**(ModelSelectEntry / ModelOptionDesc):TUI 自己那份枚举
// (tui/app.go)走的是同一套,两端不可能漂移。不可用的条目**不藏**(藏了用户会以为不存在),
// 排到最后并把原因写进描述。
func (h *Host) modelOptions([]string) []sdk.Option {
	ms, err := h.multiSvc()
	if err != nil {
		llm, lerr := h.llm()
		if lerr != nil {
			return nil
		}
		infos, lerr2 := llm.ListModels()
		if lerr2 != nil {
			return nil
		}
		src := h.providerShort()
		entries := make([]sdk.ModelSelectEntry, 0, len(infos))
		for _, m := range infos {
			entries = append(entries, sdk.NewModelSelectEntry(m.ID, m, src))
		}
		return modelEntriesToOptions(entries)
	}
	all := ms.ListAllModels()
	entries := make([]sdk.ModelSelectEntry, 0, 64)
	for _, pl := range all {
		if pl.Err != nil || len(pl.Models) == 0 {
			continue
		}
		for _, m := range pl.Models {
			entries = append(entries, sdk.NewModelSelectEntry(pl.Name+"|"+m.ID, m, pl.Name))
		}
	}
	return modelEntriesToOptions(entries)
}

// modelEntriesToOptions 排序并转成选择器要的 []sdk.Option。
func modelEntriesToOptions(entries []sdk.ModelSelectEntry) []sdk.Option {
	sorted := sdk.SortModelSelectEntries(entries)
	opts := make([]sdk.Option, 0, len(sorted))
	for _, e := range sorted {
		opts = append(opts, sdk.Option{Value: e.Value, Desc: e.Desc})
	}
	return opts
}

// providerShort 当前 provider 域名短名(模型来源备注)。
func (h *Host) providerShort() string {
	llm, err := h.llm()
	if err != nil {
		return "?"
	}
	base, _, ok := llm.ProviderInfo()
	if !ok {
		return "?"
	}
	return providerShortFromURL(base)
}

// providerShortFromURL URL → 来源短名(纯函数):api.siliconflow.cn → siliconflow。
func providerShortFromURL(u string) string {
	parsed, err := url.Parse(u)
	if err != nil || parsed.Hostname() == "" {
		// 非法/无主机:回退原始串(避免凭空猜来源)
		return strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	}
	h := strings.TrimPrefix(parsed.Hostname(), "api.")
	if i := strings.Index(h, "."); i > 0 {
		h = h[:i]
	}
	if h == "" {
		return "?"
	}
	return h
}

// modelDesc 模型选项来源备注(纯函数):(来源),归属前缀不同时附带 (来源/归属)。
func modelDesc(id, ownedBy, src string) string {
	if ownedBy != "" && !strings.HasPrefix(id, ownedBy+"/") {
		return fmt.Sprintf("%s (来源 %s/归属 %s)", id, src, ownedBy)
	}
	return fmt.Sprintf("%s (来源 %s)", id, src)
}

// —— 通用辅助 ——
