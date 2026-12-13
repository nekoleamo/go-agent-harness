// Package hostintcmd 提供 host-internal-commands 插件:B3 命令下沉——
// 原 TUI 内部命令(thinking/model/provider/sandbox/plugins/settings/export/compact/workspace/session/reload)
// 注册进宿主 ctx.commands,使任意 profile(web/TUI/headless)经 / 前缀通用。
// 命令逻辑纯服务注入(经 Ctx 逐运行期取服务,不依赖 UI);UI 刷新由标准事件驱动
// (cwd/workspace-switched、cwd/session-switched),TUI 不再重复注册同名(判重跳过)。
package hostintcmd

import (
	"strings"

	"github.com/nekoleamo/go-agent-harness/internal/providerfile"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// Plugin 实现 host-internal-commands。requires ctx.commands(可选:未装配跳过)。
type Plugin struct{}

func (p *Plugin) Name() string { return "host-internal-commands" }

// Start 注册内部命令进 ctx.commands(同名已存在则跳过:防与 TUI 双注册冲突,先到先得)。
func (p *Plugin) Start(c sdk.Ctx, m *sdk.Manifest) (sdk.Disposer, error) {
	var cmds sdk.CommandRegistry
	if err := c.Inject("ctx.commands", &cmds); err != nil {
		return func() {}, nil // 无命令注册表:跳过(命令不可用,不静默报错于装配)
	}
	h := &Host{c: c, m: m}
	disposers := []sdk.Disposer{}
	for _, spec := range h.specs() {
		if e, ok := desktopEntries[spec.Name]; ok {
			spec.Desktop = e
		}
		if _, ok := cmds.Get(spec.Name); ok {
			continue // 防重:已有注册(如 TUI 先装配)不覆盖
		}
		d, err := cmds.Register(spec)
		if err != nil {
			continue // 注册表拒绝(冲突等):跳过,不中断装配
		}
		disposers = append(disposers, d)
	}
	return func() {
		for i := len(disposers) - 1; i >= 0; i-- {
			disposers[i]()
		}
	}, nil
}

// Host 命令执行器:经 Ctx 逐次注入服务(与 TUI 原实现同款,去 UI 状态耦合)。
// m 只用于读 data 配置(如 export_open_browser),为空时全走缺省值。
type Host struct {
	c sdk.Ctx
	m *sdk.Manifest
}

// specs 命令定义(与 TUI registerInternalCommands 同源;仅执行层去 UI 同步)。
func (h *Host) specs() []sdk.CommandSpec {
	return []sdk.CommandSpec{
		{Name: "thinking", Usage: "/thinking off|low|medium|high", Desc: "思考等级", Run: h.cmdThinking,
			Args: []sdk.ArgLevel{{Options: func([]string) []sdk.Option {
				return []sdk.Option{{Value: "off", Desc: "关闭思考"}, {Value: "low", Desc: "低等级"}, {Value: "medium", Desc: "中等级"}, {Value: "high", Desc: "高等级"}}
			}}}},
		{Name: "model", Usage: "/model <名>", Desc: "切换模型(枚举聚合全部 provider,选中自动切所属 provider)", Args: []sdk.ArgLevel{{Options: h.modelOptions, FreeArgs: func([]string) []string { return []string{"模型名"} }}}, Run: func(args []string) (string, error) {
			if len(args) < 1 {
				return "", errString("/model <名称> 切换模型")
			}
			model := args[0]
			name := ""
			if i := strings.Index(model, "|"); i > 0 {
				name, model = model[:i], model[i+1:]
			}
			if name != "" {
				if err := h.switchProvider(name); err != nil {
					return "", errString(err.Error())
				}
			}
			llm, err := h.llm()
			if err != nil {
				return "", errString(err.Error())
			}
			llm.SetModel(model)
			// 联动:持久化活跃 provider 的 model(重启后模型与端点保持一致)
			if err := providerfile.UpdateModel(model); err != nil {
				return "已切换模型 " + model + ",但持久化同步失败: " + err.Error(), nil
			}
			// 当前角色声明了模型 → 本条设置**这一会话**不会生效(每回合请求都被角色盖回)。
			// 不报错(会话档仍是合法状态,停用角色后就生效),但必须说清 —— 否则就是个静默失效。
			if rm := h.roleModel(); rm != "" {
				return "会话模型 -> " + model + "(当前角色已声明 " + rm + ",实际按角色跑;停用角色后本设置生效)", nil
			}
			return "", nil
		}},
		{Name: "provider", Usage: "/provider show|add|use|set|unset|remove|clear", Desc: "配置 LLM 提供商(多 provider 并存/show|add|use|set|unset|remove|clear)", Run: h.cmdProvider,
			Args: []sdk.ArgLevel{
				{Options: func([]string) []sdk.Option {
					return []sdk.Option{
						{Value: "show", Desc: "列出全部提供商(活跃标★,凭据打码)"},
						{Value: "add", Desc: "新增并存(baseUrl apiKey [model];名自动=域短名,首个自动活跃)"},
						{Value: "use", Desc: "切换活跃(枚举现有)"},
						{Value: "set", Desc: "编辑当前活跃的端点/凭据/模型(立即生效+持久化)"},
						{Value: "unset", Desc: "逐项删除活跃字段(恢复 env/样板)"},
						{Value: "remove", Desc: "删除单条(枚举现有;删活跃自动顺延,删空回退 env/样板)"},
						{Value: "clear", Desc: "全部清除+运行时复位"},
					}
				}},
				{Options: h.providerLevel2, FreeArgs: h.providerFree2},
			}},
		{Name: "sandbox", Usage: "/sandbox ro|ws|full|sync [on|off]", Desc: "运行期切沙箱档/切换审批档联动", Run: h.cmdSandbox,
			Args: []sdk.ArgLevel{
				{Options: func([]string) []sdk.Option {
					return []sdk.Option{{Value: "ro", Desc: "只读"}, {Value: "ws", Desc: "工作区写入"}, {Value: "full", Desc: "完全访问"},
						{Value: "sync", Desc: "审批档联动开关(off = 沙箱档位独立生效)"}}
				}},
				{Options: sandboxSyncLevel},
			}},
		{Name: "approval", Usage: "/approval open|smart|strict", Desc: "运行期切审批档", Run: h.cmdApproval,
			Args: []sdk.ArgLevel{{Options: func([]string) []sdk.Option {
				return []sdk.Option{{Value: "open", Desc: "开放:危险操作直接放行"}, {Value: "smart", Desc: "智能:命中危险模式弹确认"}, {Value: "strict", Desc: "严格:危险操作直接拒绝"}}
			}}}},
		{Name: "plugins", Usage: "/plugins list|on|off|default <id>", Desc: "进程内插件的插拔/持久开关(**第三方外部进程的插件走 /install 的启停**,这里对它无效)", Run: h.cmdPlugins,
			Args: []sdk.ArgLevel{
				{Options: func([]string) []sdk.Option {
					return []sdk.Option{{Value: "list", Desc: "列出插件"}, {Value: "on", Desc: "加载并持久启用"}, {Value: "off", Desc: "卸载并持久关闭"}, {Value: "default", Desc: "恢复配置默认"}}
				}},
				{Options: func(picked []string) []sdk.Option {
					if len(picked) < 2 || picked[1] == "list" {
						return nil
					}
					var mgr sdk.PluginManager
					if err := h.c.Inject("ctx.pluginManager", &mgr); err != nil {
						return nil
					}
					var opts []sdk.Option
					for _, info := range mgr.List() {
						opts = append(opts, sdk.Option{Value: info.ID, Desc: info.Type})
					}
					return opts
				}},
			}},
		{Name: "install", Usage: "/install list|check|enable <名>|disable <名>|prebuilt <仓库>|<仓库|目录>[@版本或commit]|uninstall <id>|trust <名>|untrust <名>",
			Desc: "外部进程插件的安装/信任/启停(**进程内插件的启停走 /plugins**,这里对它无效)。" +
				"disable 是停用(文件与登记留着),uninstall 是卸载并删除;check 只检查不装;prebuilt 装作者发布的预编译产物(不跑构建);版本可写 40 位 commit sha 以装回指定那一版", Run: h.cmdInstall,
			Args: []sdk.ArgLevel{
				{Options: func([]string) []sdk.Option {
					return []sdk.Option{
						{Value: "list", Desc: "列出已装插件与白名单状态"},
						{Value: "uninstall", Desc: "卸载(白名单条目一并撤销)"},
						{Value: "trust", Desc: "把已放置的二进制登记进哈希白名单"},
						{Value: "untrust", Desc: "从哈希白名单移除"},
					}
				}},
				{FreeArgs: func([]string) []string { return []string{"仓库地址或本地目录"} }},
			}},
		{Name: "settings", Usage: "/settings history N|off|unlimited", Desc: "历史注入", Run: h.cmdSettings,
			Args: []sdk.ArgLevel{
				{Options: func([]string) []sdk.Option { return []sdk.Option{{Value: "history", Desc: "历史条数"}} }},
				{Options: func([]string) []sdk.Option {
					return []sdk.Option{
						{Value: "off", Desc: "关闭历史注入"},
						{Value: "unlimited", Desc: "不限条数"},
						{Value: "20", Desc: "最近 20 条"},
						{Value: "50", Desc: "最近 50 条"},
						{Value: "100", Desc: "最近 100 条"},
						{Value: "200", Desc: "最近 200 条"},
					}
				}, FreeArgs: func([]string) []string { return []string{"条数(off|unlimited|数字)"} }},
			}},
		{Name: "export", Usage: "/export [path]", Desc: "导出会话(.html 结尾→自包含网页;否则 jsonl)", Run: h.cmdExport,
			// 自由级断点:回车直接执行(默认路径 jsonl);输入路径回车则导出到该路径
			Args: []sdk.ArgLevel{{FreeArgs: func([]string) []string { return []string{"路径?"} }}}},
		// 技能包(第一百零七批):与 Web 的 /api/skillpack 同一实现(校验/格式/回滚都在
		// internal/skillpack),这里只做参数解析与落盘 —— 角色私有技能随角色包走,不在此列。
		{Name: "skill-export", Usage: "/skill-export <技能名> [路径]", Desc: "导出共享技能为技能包(.zip,含 SKILL.md)",
			Run: h.cmdSkillExport,
			Args: []sdk.ArgLevel{
				{FreeArgs: func([]string) []string { return []string{"技能名"} }},
				{FreeArgs: func([]string) []string { return []string{"路径?(默认工作区)"} }},
			}},
		{Name: "skill-import", Usage: "/skill-import <包路径> [--as 名] [--overwrite]", Desc: "导入技能包(同名默认拒;--overwrite 才覆盖,旧份进回收站)",
			Run:  h.cmdSkillImport,
			Args: []sdk.ArgLevel{{FreeArgs: func([]string) []string { return []string{"包路径(.zip)"} }}}},
		// 角色包命令面(第一百零八批):与 Web 的 /api/rolepack 同一实现。TUI/headless 此前
		// 只能回设置面板才能分享角色 —— 这是补上的那条路。
		{Name: "role-pack", Usage: "/role-pack export <标识> [路径] | import <包路径> [--as 名] [--overwrite]",
			Desc: "角色包(定义 + 工作规则 + 私有技能,单个 zip):导出 / 导入(同名默认拒,--overwrite 才覆盖,旧份进回收站)",
			Run:  h.cmdRolePack,
			Args: []sdk.ArgLevel{
				{Options: func([]string) []sdk.Option {
					return []sdk.Option{{Value: "export", Desc: "导出角色为 .zip"}, {Value: "import", Desc: "导入角色包"}}
				}},
				{FreeArgs: func(picked []string) []string {
					// picked[0] **恒为命令名**,第一级值在 picked[1] —— 这里曾经写成 picked[0],
					// 于是 export 那条提示永远不生效(一直显示"包路径(.zip)")。
					if len(picked) > 1 && picked[1] == "export" {
						return []string{"角色标识", "路径?"}
					}
					return []string{"包路径(.zip)"}
				}},
			}},
		// 跨会话记忆(第一百零九批):子命令 + 自由文本(记忆正文是自然语言)。
		{Name: "memory", Usage: "/memory status|list [--kind <类型>] [--auto] [--stale <天数>]|add [--project] <内容>|rm <序号>|rm --from <会话>|on|off|project|scope [<一句话>|--clear]|probe <一句话>|propose <内容>|candidates|accept <序号>|reject <序号>|accept-all|reject-all|history [--project <key>]|import <文件>|export [路径] [--force]|prune [天数]|extract on|off",
			Desc: "跨会话记忆:记住跨对话要长期遵守的事(偏好、约定、口径);每轮带进上下文,按预算截断;propose 先进候选池(不进上下文),确认后才生效",
			Run:  h.cmdMemory,
			Args: []sdk.ArgLevel{
				{Options: func([]string) []sdk.Option {
					return []sdk.Option{
						{Value: "status", Desc: "总览(条数/自动调取/自动提取账本/模型自记)"},
						{Value: "list", Desc: "看全部记忆(可加 --kind/--auto/--stale 过滤)"},
						{Value: "add", Desc: "记住一条(加 --project 只在本项目生效)"},
						{Value: "rm", Desc: "删一条(按序号)或按来源整段删"},
						{Value: "on", Desc: "开启注入"},
						{Value: "off", Desc: "关闭注入(记忆仍留着)"},
						{Value: "project", Desc: "看本项目记忆"},
						{Value: "scope", Desc: "看/设本项目的收录范围(这个文件收什么)"},
						{Value: "probe", Desc: "试查:如果现在问这句,会注入什么(只读诊断)"},
						{Value: "propose", Desc: "提一条候选(先进候选池,确认后才进上下文)"},
						{Value: "candidates", Desc: "看候选池"},
						{Value: "accept", Desc: "转正一条候选(按序号)"},
						{Value: "reject", Desc: "丢弃一条候选(按序号)"},
						{Value: "accept-all", Desc: "全部转正"},
						{Value: "reject-all", Desc: "清空候选池"},
						{Value: "history", Desc: "看历史语料(只读,带来源)"},
						{Value: "import", Desc: "导入 mnemo sync export 的结论层"},
						{Value: "export", Desc: "导出结论层(可读可改的 markdown)"},
						{Value: "prune", Desc: "清理会话检索库(默认保留 180 天)"},
						{Value: "extract", Desc: "自动提取状态(该能力已下线)"},
					}
				}},
				{FreeArgs: func(picked []string) []string {
					// 逐个子命令给精确提示:一句泛泛的"子命令后的内容(可选)"等于没提示 ——
					// 用户根本不知道 list 还支持过滤参数、extract 只认 on|off。
					// 注意 picked[0] **恒为命令名**,第一级值在 picked[1]。
					if len(picked) < 2 {
						return nil
					}
					switch picked[1] {
					case "list":
						return []string{"--kind <preference|convention|decision|pitfall|env> | --auto | --stale <天数>?"}
					case "add":
						return []string{"[--project] 要记住的内容"}
					case "rm":
						return []string{"<序号> | --from <会话>"}
					case "propose":
						return []string{"要提的候选内容"}
					case "accept", "reject":
						return []string{"<候选序号>"}
					case "extract":
						return []string{"status | off"}

					case "prune":
						return []string{"[保留天数]"}

					case "history":
						return []string{"--project <key>?"}

					case "import":
						return []string{"<文件路径>"}

					case "export":
						return []string{"[导出路径] [--force]"}
					case "scope":
						return []string{"<一句话:这个文件收什么> | --clear"}
					case "probe":
						return []string{"要试查的一句话"}
					case "status", "candidates", "accept-all", "reject-all", "on", "off", "project":
						return nil // 无参数:选中即执行
					}
					return []string{"子命令后的内容(可选)"}
				}},
			}},
		{Name: "compact", Usage: "/compact [指示词]", Desc: "手动滚动摘要压缩(立即折叠旧历史;指示词仅作记录)", Run: h.cmdCompact,
			Args: []sdk.ArgLevel{{FreeArgs: func([]string) []string { return []string{"指示词?"} }}}},
		{Name: "workspace", Usage: "/workspace [目录]", Desc: "切换工作区(项目):最近使用列表选择或输入新目录,切换即开新会话",
			Args: []sdk.ArgLevel{
				{Options: h.workspaceOptions, FreeArgs: func([]string) []string { return []string{"目录路径"} }},
				{FreeArgs: func(picked []string) []string {
					if len(picked) >= 2 && picked[1] == workspaceNewSentinel {
						return []string{"目录路径"}
					}
					return nil // 选了具体历史目录:直接执行
				}},
			},
			Run: h.cmdWorkspace},
		{Name: "session", Usage: "/session list|switch|new|current", Desc: "会话管理:列出/切换/新建/查看", Run: h.cmdSession,
			Args: []sdk.ArgLevel{
				{Options: func([]string) []sdk.Option {
					return []sdk.Option{{Value: "list", Desc: "列出已有会话文件"}, {Value: "switch", Desc: "切换到已有会话(二级选择)"}, {Value: "new", Desc: "新建会话(空历史)"}, {Value: "current", Desc: "查看当前会话"}}
				}},
				{Options: h.sessionSwitchOptions},
			}},
		{Name: "reload", Usage: "/reload", Desc: "热重载指令文件(AGENTS.md 层级/全局/附加;外部编辑即生效)", Run: h.cmdReload},
		// S 组三端优化(2026-09-18):只读诊断命令,宿主实现 → TUI/Web/headless 同源可用。
		{Name: "context", Usage: "/context [all]", Desc: "上下文占用分解(真实 token + 本地估算;不发模型请求)", Run: h.cmdContext,
			Args: []sdk.ArgLevel{{Options: func([]string) []sdk.Option {
				return []sdk.Option{{Value: "all", Desc: "展开逐工具 schema 成本"}}
			}}}},
		{Name: "recap", Usage: "/recap", Desc: "本地会话速览(轮数/工具/文件/最近问答;纯本地不调模型)", Run: h.cmdRecap},
		// 跨会话用量(2026-10-23):看板的「用量」卡与 /context 都是**当前会话**的账,
		// ctx.usageStats 又是进程内累计(重启清零)⇒「这段时间一共花了多少」此前无解。
		// 数据在盘上的 session/usage 事件里,只读扫描(internal/usageindex),不调模型。
		{Name: "usage", Usage: "/usage [天数|all]", Desc: "跨会话 token 用量(默认近 30 天;只读本地会话账本,不调模型)", Run: h.cmdUsage,
			Args: []sdk.ArgLevel{{FreeArgs: func([]string) []string { return []string{"天数|all?"} }}}},
		// D2:规划只读视图(计划落盘了却没人看得见 —— 人只能问模型"到第几步了")。
		{Name: "plan", Usage: "/plan [规划id]", Desc: "查看规划进度(目标/步骤/完成度;只读,不发模型请求)", Run: h.cmdPlan,
			Args: []sdk.ArgLevel{{FreeArgs: func([]string) []string { return []string{"规划id?"} }}}},
		// D2 的另一半(2026-10-23):待办只读视图。Web 有看板,TUI 此前只能问模型。
		// 读 internal/todostore(与工具同一份文件),**不经**工具流水线(不触发审批、
		// 不往会话里塞一条模型没请求过的工具结果)。
		{Name: "todo", Usage: "/todo [pending|in_progress|completed|all] | /todo <任务id>", Desc: "查看待办清单(状态/完成度/依赖;只读,不发模型请求)", Run: h.cmdTodo,
			Args: []sdk.ArgLevel{{Options: func([]string) []sdk.Option {
				return []sdk.Option{
					{Value: "in_progress", Desc: "只看进行中"},
					{Value: "pending", Desc: "只看待办"},
					{Value: "completed", Desc: "只看已完成"},
					{Value: "all", Desc: "全部(含已完成)"},
				}
			}}, {FreeArgs: func([]string) []string { return []string{"任务id?"} }}}},
		// 刻意叫 websearch 而不是 search:/search 是 **TUI 专属**命令(UI 元素搜索),
		// 宿主命令与 UI 命令同名会让两处帮助都变得含混(测试里有这条断言)。
		{Name: "websearch", Usage: "/websearch [测试 <词>]", Desc: "联网搜索配置诊断(在用哪家/端点/key 有无;可实跑一次)", Run: h.cmdSearch,
			Args: []sdk.ArgLevel{{Options: func([]string) []sdk.Option {
				return []sdk.Option{{Value: "测试", Desc: "顺便实跑一次,看通路与耗时"}}
			}}, {FreeArgs: func([]string) []string { return []string{"测试词?"} }}}},
		{Name: "cache", Usage: "/cache [n]", Desc: "缓存命中率诊断(前缀指纹序列;定位命中率为什么低;只读)", Run: h.cmdCache,
			Args: []sdk.ArgLevel{{FreeArgs: func([]string) []string { return []string{"显示条数?"} }}}},
		// S-P1-1 变更审查面:数据来自捕获的写操作(tool-files 落 file/change),不依赖 git。
		// 自由参数级断点:回车直接看清单;输入路径回车看该文件逐行 diff。
		{Name: "diff", Usage: "/diff [路径]", Desc: "本会话文件改动清单与逐行 diff(来自捕获的写操作,不依赖 git)", Run: h.cmdDiff,
			Args: []sdk.ArgLevel{{FreeArgs: func([]string) []string { return []string{"路径?"} }}}},
		// 回合取消:通用命令 —— 任意 UI(TUI/Web/headless)
		// 都能用 /stop 取消当前回合,与 TUI Esc、Web 取消按钮共用 ctx.turnControl。
		{Name: "stop", Usage: "/stop", Desc: "取消当前回合(等价 TUI Esc / Web 取消按钮)", Run: h.cmdStop},
	}
}

// desktopEntries 命令 → 桌面端入口声明(P7c,sdk/desktop.go)。
//
// 集中成一张表而不是散在各个 spec 字面量里:一是加一行就能补一个入口,二是契约测试
// (tests/desktop_entry_guard_test.go)按「能力」去重,同一个能力多个命令不会重复计。
// 口径与 docs/CLIENT_STRATEGY.md 附表 A 一致:`Pending` = 落点已定、组件待 7d 交付,
// 契约测试对 Pending 项暂不要求组件存在,但会把它列进待落地清单逼逐个转正。
var desktopEntries = map[string]sdk.DesktopEntry{
	// ⑤⑥ 上下文分解与缓存指纹:同一张诊断视图的两段(P1/P2 的验收数字从这里读)
	"context": {Capability: "context-breakdown", Kind: sdk.DesktopView, View: "SettingsDiagSection", Pending: true},
	"cache":   {Capability: "cache-fingerprints", Kind: sdk.DesktopView, View: "SettingsDiagSection", Pending: true},
	// ⑦ 跨会话用量:看板的 usage 卡只聚合当前会话,跨会话账要单独的视图
	"usage": {Capability: "usage-cross-session", Kind: sdk.DesktopView, View: "UsageCrossSessionView", Pending: true},
	// ⑧ 会话速览
	"recap": {Capability: "session-recap", Kind: sdk.DesktopView, View: "SessionRecapView", Pending: true},
	// ⑨ 规划进度(注意:看板的 plan 卡是**定时任务**,不是这个)
	"plan": {Capability: "plan-progress", Kind: sdk.DesktopView, View: "PlanProgressView", Pending: true},
	// ⑩ 待办清单(后端 /api/todo 早就有,前端零调用)
	"todo": {Capability: "todo-list", Kind: sdk.DesktopView, View: "TodoListView", Pending: true},
	// ⑪ 联网搜索诊断(含实跑一次)
	"websearch": {Capability: "websearch-diagnosis", Kind: sdk.DesktopView, View: "SearchDiagView", Pending: true},
	// ② rolepack 导入:面板已有「导入」按钮,缺包内容树与逐条拒绝原因
	"role-pack": {Capability: "rolepack-import", Kind: sdk.DesktopPanel, View: "SettingsRoleSection", Section: "role", Pending: true},
	// ③ 会话记忆库(设置·会话检索库):面板已有,缺会话库自己的命中测试
	"memory": {Capability: "memory-library", Kind: sdk.DesktopPanel, View: "SettingsMemoryLibrary", Section: "memory"},
}

// —— 执行器 ——

type errString string

func (e errString) Error() string { return string(e) }

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// maskKey 凭据打码(展示用):保留前 4 后 4,中间掩码;短 key 全掩。
func maskKey(k string) string {
	if k == "" {
		return ""
	}
	r := []rune(k)
	if len(r) <= 8 {
		return "***"
	}
	return string(r[:4]) + "…" + string(r[len(r)-4:])
}
