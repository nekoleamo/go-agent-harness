# go-agent-harness(gah)

> [English](./README_EN.md) | 简体中文(两份同步维护)

**Go 实现的编程代理 Harness** —— 单静态二进制交付,零运行时依赖;微内核 + 一切皆插件(profile→bundle→patch),TUI / Web / headless 三端同源。

- **用法教程**(安装 / 运行形态 / 命令与工具清单 / Web / 配置与数据根 / MCP·ACP / 插件安装 / 构建发行):[docs/GUIDE.md](./docs/GUIDE.md)
- 插件开发:[docs/PLUGIN_DEV.md](./docs/PLUGIN_DEV.md) · 插件总览:[plugins/README.md](./plugins/README.md)
- 设计文档与交付记录为本地资料,不随仓库分发;对外交付总览 = 本文 + GUIDE + 提交历史

## 一、项目定位

- **单一静态二进制**:`CGO_ENABLED=0`,四目标交叉编译(darwin / windows × amd64 / arm64);实测单文件 31.7–34.7 MiB、gz 14.4–16.1 MiB(darwin/arm64 最小、windows/amd64 最大;2026-12 四目标实测),体积门 ≤35 / ≤18 MiB(`scripts/size-check.sh`)。**Linux 自 2026-11-20 起不再支持**(源码里的 Linux 分支仍可自行构建,但不再产出发行产物、也不再在 CI 上验证)。
- **零运行时依赖**:无 node 运行时、无 node_modules、无版本管理器;裸环境 `env -i` 可直接启动。
- **完全便携**:数据根 = 二进制同级 `gah-data/`,首次启动自动创建;部署目录内 `gah` + `gah-data/` 即完整,升级只换单文件。
- **三端同源**:TUI、Web(前端 `go:embed` 内嵌)、headless 是同一进程的三个 profile;桌面壳复用同一个 sidecar 产物。
- **桌面壳纯 Go**:0.10.0 起桌面壳用 [mygo](https://github.com/egoist/mygo)(webview 模式,`CGO_ENABLED=0`,mac/Windows 同构);渲染器仍是系统 WebView,页面仍是 gah 自己那份。旧 Wails v3 壳已从仓库删除,不再保留第二套壳。

## 二、功能特性

| 能力 | 说明 |
|---|---|
| **微内核** | `core/` 仅含 ctx / event / plugin(拓扑 + 热重载)/ config(profile→bundle→patch)/ boot,零业务逻辑 |
| **一切皆插件** | 会话、LLM 路由、工具、沙箱、审批、Agent 循环、界面均为插件;`/plugins` 运行期插拔,卸载即撤销副作用 |
| **双界面 + headless** | TUI(bubbletea v2)与 Web(Vue 3)能力对等、共享同一 `$GAH_HOME`;`--profile headless` 供 CI/脚本一次性跑 |
| **ReAct 循环** | `pre-step → llm/stream → tool/call* → turn/end`,步数上限可配(缺省不限) |
| **回合内转向** | 回合运行中回车即把消息注入当前回合;注入不成转「待发」,`Alt+Up` 取回 |
| **工具流水线** | MCP 兼容 schema;`pre-execute`(可 veto)→ execute → post-execute → result 广播;错误结构化回传 |
| **LLM 统一域模型** | OpenAI 兼容适配器(DeepSeek / OpenAI / Ollama / vLLM / Kimi …)+ Anthropic 适配器 + mock;多 provider 并存 |
| **沙箱三档** | read-only / workspace-write / full-access;写路径统一裁决,`shell` 的重定向与输出旗标同口径;macOS seatbelt 在进程树层面兜底(Linux Landlock 实现保留在源码里,但 Linux 已不在发行矩阵) |
| **审批三档** | open / smart(默认,弹确认且不超时)/ strict;无确认通道一律安全拒绝 |
| **会话与上下文** | 项目级隔离、多会话、fork/clone/tree、超预算滚动摘要、`/cache` 命中率诊断、`/usage` 跨会话用量 |
| **多会话并行** | Web/桌面端页签各自独立跑;同一会话内严格串行,会话日志单写者 |
| **任务与计划** | 后台任务、workflow(starlark)、子代理 fanout、worktree 隔离、定时计划(中文排期控件,含农历;**默认停用**,重开见下) |
| **提示通道** | `ctx.notices` 面向人发提示(不进会话、不计 token);TUI 走终端通知,桌面壳走系统通知 |
| **MCP / ACP 双向** | MCP client 桥与 server 端;`gah acp` 被编辑器当一等 agent,`acp-client` 把任务委派给外部编码 agent |
| **插件安装** | CLI `/install` / Web 面板共用一份内核;来源固定与漂移守卫、`--prebuilt` 免构建脚本、完整性闸、随时启停 |
| **桌面壳** | Go + [mygo](https://github.com/egoist/mygo)(webview 模式):托盘(左键双击显示/隐藏窗口,单击弹菜单,右键直接弹菜单)、通知、开机自启、单实例、多会话窗口、托盘概览浮层(在不在跑/失联就看它)、`gah-shell.log` 诊断;自动更新(自持 ed25519 清单 + 独立安装器,Windows 便携版也能就地升级) |
| **领域定制** | 角色包扩 `templates/`(只读索引)与 `recipes/`(按需读配方);内置样例覆盖工程 / 行政 / 财务 / 办公四领域,导入导出走 rolepack 三道闸(名/family/包上限) |
| **工具分档** | `core` / `deferred` 两档:按需工具不下发 schema,`tool_discover` 现查、`tool_activate` 现开(`defer_rest` / `tools_exclude` 可配) |
| **记忆内嵌** | 会话检索走**内嵌 mnemo 引擎**(零模型、恒 base 档),会话落盘写时直通;`/memory` 命令面(浏览 / 清理 / 导入 / 导出) |
| **文档预览** | 一套块模型 + 四端渲染(markdown / 文本 / 代码 / CSV / notebook / PDF / Office),Web 工作台、TUI pager、`gah doc` |


## 三、上手(最小)

```bash
git clone https://github.com/nekoleamo/go-agent-harness && cd go-agent-harness
go build -o gah ./cmd/gah && ./gah      # 首次启动在二进制同级建 gah-data/
```

- **不想装 Go**:到 [Releases](https://github.com/nekoleamo/go-agent-harness/releases/latest) 取
  `setup.exe`(Windows)或 `.dmg`(macOS)。未购签名证书,首次打开按系统提示放行一次即可。
- **必须先接一个模型**才能对话:Web 面板「设置 → Provider」填 base_url / key / model(本地 Ollama
  也能用);也可直接写 `gah-data/config/provider.yaml`。
- 退出 = `Ctrl+C` 连按两次;`!` 开头直接执行 shell 命令(与模型工具同一条沙箱/审批管线)。

其余内容(三种运行形态、全局安装、CLI 参数、TUI 命令表、工具清单、Web 面板、环境变量、
数据根、MCP/ACP、插件安装、构建与发行)见 **[docs/GUIDE.md](./docs/GUIDE.md)**。

## 四、项目结构

```
├── cmd/gah/      # boot:profile 装配 + CLI 参数
├── core/         # 微内核:ctx / event / plugin / config / boot
├── sdk/          # 插件唯一依赖的接口与域模型(独立 module)
├── bundles/      # bundle 装配(base / tui / web / register)
├── plugins/      # host / adapter / policy / tool / mcp / ui 分类插件(catalogue 为事实源)
├── extplugins/   # 外部进程插件入口
├── tui/          # bubbletea v2 界面
├── web/          # Web 服务端(SSE/WS + REST + 静态托管)
├── web-src/      # Vue 3 + Vite + TS 前端(产物内嵌)
├── desktop/      # Go 桌面壳(mygo webview 模式)+ desktopman 更新清单工具
├── tests/        # 端到端与卸载矩阵
└── scripts/      # 构建 / 发行 / 门禁 / 校验
```

## 五、协议

**MIT License**(见 [LICENSE](./LICENSE),© 2026 nekoleamo):可任意使用、修改、商用闭源分发。
