# plugins/ 插件目录总览

一切能力皆插件:每个插件一个独立包(仅 import `sdk/`),经 `catalogue/` 单一事实源登记,装配层按配置树 enabled 启停。分组仅为可读性整理,不改包名/接口/装配语义。

```
plugins/
├── catalogue/   # 汇总事实源:每个插件的工厂 + Manifest(provides/requires)+ bundle 归属
├── host/        # 宿主级服务(Agent 能力宿主,内置)
├── adapter/     # LLM 提供商适配器
├── policy/      # 策略(沙箱/审批)
├── tool/        # 内置工具(注意:已在 M6.9 外部化为 extplugins/,默认 enabled:false)
├── mcp/         # MCP 桥/服务端
└── ui/          # 界面
```

| 类别 | 插件 | 职责 | 依赖(requires) |
|---|---|---|---|
| host | host-session-log | 会话日志:追加式事件流 + 模型历史投影(ctx.sessions) | — |
| host | token-compress | 滚动摘要压缩(超预算回调压缩器);折叠后可选**模型摘要**升级(回合后异步补写,失败/被抢先 ⇒ 保持抽取式) | ctx.sessions |
| host | host-llm-summary | 滚动摘要的**模型摘要**实现(ctx.sessionSummarizer,可替换):结构化摘要(任务/改动/决定/未完成/错误);输入预算 8KB + 脱敏 + 严格 JSON;模型不可用 ⇒ 显式报错(调用方保持抽取式) | —(ctx.llm 可选) |
| host | host-tools | 工具注册表(ctx.tools) | — |
| host | host-tool-offload | 工具结果的**数据面/控制面分流**(第一百六十五批):超预算(默认 2 万字符)时原文进 `ToolResult.Data`(只给界面与会话记录,**永不进模型上下文**),模型只吃「头 + 省略说明 + 尾」;`data.limit=0` 关闭、`data.skip_tools` 按工具豁免 | ctx.tools |
| host | host-system-prompt | 系统提示组装(ctx.systemPrompt) | — |
| host | host-llm | LLM 注册表 + 路由 + 重试(ctx.llm) | — |
| host | host-commands | 斜杠命令注册表(ctx.commands) | — |
| host | host-agent-loop | 默认 ReAct 回合循环(ctx.agentLoop) | ctx.sessions/ctx.llm/ctx.tools/ctx.systemPrompt |
| host | host-cwd-sessions | 项目级会话隔离 + 多会话切换(ctx.cwdSessions) | ctx.sessions |
| host | host-session-summary | 会话概述(F 组 F3):ctx.sessionSummary——LLM 生成「标题+一句话+主题词」,落 meta.json 缓存;回合后自动生成(默认开) + 全局单飞 + 每会话节流 | ctx.cwdSessions(;ctx.llm 可选) |
| host | host-usage-stats | 会话 token 统计 + 模型窗口解析(ctx.usageStats) | — |
| host | host-skills | 技能机制(SKILL.md 扫描;提供 ctx.skills 索引/过滤/重扫) | ctx.tools/ctx.systemPrompt |
| host | host-roles | 角色(人设+工作规则+技能挂载+可选模型/思考档/工具排除/只能收紧的权限档):$GAH_HOME/roles/<id>/,身份槽片段 + /role 命令(含 export/import 角色包)+ 只读 list_roles/read_role;驱动 ctx.skills 可见性过滤;导出/导入走 internal/rolepack | ctx.tools/ctx.systemPrompt/ctx.skills(;ctx.commands/ctx.notices 可选) |
| host | host-jobs | 后台任务(ctx.jobs) | ctx.tools |
| host | host-schedule | 定时任务(NOND-W4):ctx.schedule——5 字段 cron 计划(分 时 日 月 周),到点经既有回合入口(agentLoop→tools,仍受审批/沙箱裁决)跑一轮;计划落 $GAH_HOME/schedules/*.yaml;无人值守运行 = 无确认通道 → 需审批的动作一律拒绝 | ctx.agentLoop/ctx.commands(;ctx.turnControl 可选) |
| host | host-fanout | 子代理编排(ctx.fanout) | ctx.llm/ctx.tools/ctx.systemPrompt |
| host | host-worktrees | 受管 git worktree(S-P1-4):ctx.worktrees——建立/列出/回收独立工作目录(落 $GAH_HOME/worktrees/,不污染用户仓库)+ `/worktree` 命令;供子代理隔离运行(沙箱写范围收窄到该 worktree);非 git 仓库显式报错,worktree 默认保留、回收时分支保留 | ctx.commands(可选)/ctx.sandbox(可选,均惰性注入) |
| host | host-plugin-manager | 运行期插拔(ctx.pluginManager) | — |
| host | host-notices | 提示通道(NOND-N1):ctx.notices——「需要人回来的时刻」主动提示(后台任务终态/定时计划失败或跳过/回合报错),一人发多端收(Web toast / TUI 状态行 / 桌面壳系统通知);进程内环形缓冲不落盘、不进会话记录,重连靠 List(sinceID) 回填(丢弃显式标 gap) | —(ctx.jobs/ctx.schedule 惰性注入,用于提示文案) |
| host | host-bridge | 外部插件桥(加载 home/plugins 外部进程,GAH_CB_ADDR 回调) | ctx.tools/ctx.jobs/ctx.fanout/ctx.extplugins |
| host | host-backup | 整体备份/恢复(M18):ctx.backup + /backup 命令;备份目录 $GAH_HOME/backups(排除自身) | — |
| host | host-docview | 文档预览(D 组):ctx.doc(sdk.DocService)——统一块模型 + 解析器/预算/缓存/格式探测 + markdown/CSV/notebook/PDF 抽取器;四端(TUI pager/Web 工作台/`gah doc`/IM)同源渲染;`/preview` 命令发 `doc/open` 事件 | ctx.commands;ctx.sandbox(可选) |
| adapter | llm-openai-compat | OpenAI 兼容适配器(SSE + usage/缓存解析) | ctx.llm |
| adapter | llm-anthropic-compat | Anthropic 适配器(claude-* 前缀路由) | ctx.llm |
| adapter | llm-mock | 假适配器(dev/CI 无外网) | ctx.llm |
| policy | policy-sandbox | 沙箱三档(ctx.sandbox) | — |
| policy | policy-approval | 危险操作审批三档(M17):open 放行 / smart 弹确认(默认)/ strict 直接拒绝;ctx.approval 运行期切档,偏好持久化 | — |
| tool | tool-shell / tool-files / tool-web / tool-workflow / tool-memory / tool-todo / tool-session-search | 工具实现(默认关闭,已外部化;**`tool-session-search` 例外:样板 `enabled: true` 由宿主提供** —— 外部 `tool-kit` 提供它要多链一份内嵌记忆引擎,压缩后 ~1.8 MiB,2026-12-13 体积门降体时收回宿主);tool-web 含 web_fetch/web_search(M6.14,默认 Exa,data.provider 可换);tool-memory 含 memory(M10,remember/list/recall/forget);tool-todo 含 todo(M8,4 状态机 + blockedBy;T2 面板联动经 web /api/todo 演示插件 todo-panel);tool-session-search 含 session_search(S-P2-5 跨会话检索;2026-12 起查内嵌索引 `memory/mnemo.db` 而非线性扫 jsonl,默认同工作区) | ctx.tools(workflow 另需 ctx.fanout) |
| tool | tool-schedule | 定时计划(NOND-W4b):模型侧 schedule(list/add/update/remove/run);**默认停用** = 行为零变化;到点经既有回合入口跑一轮(同受沙箱/审批裁决、同落会话记录),触发时无人值守 = 需审批的动作一律拒绝(没人回答确认) | ctx.tools + ctx.schedule |
| tool | tool-doc | 文档阅读(D 组 D5):read_document(行号化+预算分页)/doc_open(发 `doc/open` 三端弹预览)/doc_list;经 ctx.doc 统一 resolver | ctx.tools + ctx.doc |
| tool | tool-image | F4 图像工具(M2):`image_ops` 七动作(info/convert/resize/crop/rotate/compress/thumbnail);编解码经 `sdk.ImageCodec` seam(宿主注册原生实现即自动优先,桌面=内置纯 Go);输出默认剥离 EXIF/GPS;EXIF 方向自动摆正并烘焙 | ctx.tools(+system.imageCodec 可选) |
| tool | tool-auto-plan | 规划模式(M11):auto_plan(create/get/list/step/confirm/complete)+ 规则注入(enable_rule,进程内装配同 host-skills,需 ctx.systemPrompt);M11-T2 联动:确认后执行期由 todo 承接(检查清单转 todo.create,执行完回 complete 归档) | ctx.tools + ctx.systemPrompt |
| tool | tool-subagent | 子代理委派(M9.1+9.2):subagent delegate/spawn/agents/agent_status/agent_kill;extplugins/tool-subagent 独立进程(回调宿主 ctx.fanout);spawn=后台带句柄不阻塞 | ctx.tools + ctx.fanout |
| mcp | mcp-bridge / mcp-server / acp-server | MCP 客户端桥 / MCP server 端 / ACP agent 端(`gah acp`:编辑器经 stdio 拉起,协议 v1) | ctx.tools / ctx.agentLoop + ctx.cwdSessions |
| adapter | acp-client | **出站 ACP**(第一百六十六批):`acp_run` 把编码任务委派给外部编码 agent(opencode/codex/claude-code/kimi/cursor…);外部 agent 的权限请求翻成 gah 审批弹窗(无审批通道 ⇒ 一律拒绝并回报);**默认停用**,需配 `data.runners` | ctx.tools |
| ui | ui-tui-app | TUI 挂载 | ctx.agentLoop/ctx.llm |
| ui | ui-web-app | Web UI 挂载(M7):SSE 下行 + REST 上行;会话/状态栏/命令/审批/会话切换;addr 默认 127.0.0.1:2233,auth_token 可选(设置后**全表面**鉴权:接口/静态/附件/UI 插件产物均需凭据,浏览器用启动日志的 #token= 地址经 POST /api/auth 换 cookie),static_dir 开发态(HMR);与 tui bundle 互斥 | ctx.agentLoop/ctx.sessions/ctx.llm + ctx.confirm(提供) |

## 维护约定

- **新增插件**:在对应类别下建包 → `catalogue/` 登记(provides/requires/bundle)→ config/ 与 internal/embed/seed/ 两份 bundle 样板同步(新增条目 bump seed-version)→ 插件只 import `sdk/`(红线:不 import core/tui/其它插件包)。
- **管理域声明**:外部化/场景专用插件在 `catalogue/` 登记时同步声明 `Manage`(external=已外部化界面勿启停 / scenario=场景专用勿启;空=常规),web/TUI 展示层透传该声明 — **勿在 web/server.go 等展示层新增硬编码名单**(2026 已清理,声明为单一事实源)。
- **外部化目标**(M6.9/P4):工具类保持外部二进制(`extplugins/` + embed 按平台拆包),内置二进制只承载 host/adapter/policy/ui。分组不影响外部化:路径变化随映射同步,编译期兜底。
- **窗口表**维护:新模型上下文窗口见 `host/host-usage-stats/modelwindows.go`(host/adapter 类插件展示时 manage 由运行态派生为 host,无需声明)。
