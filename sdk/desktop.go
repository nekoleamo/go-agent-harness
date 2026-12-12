// 桌面端入口声明(P7c):一个命令或工具在桌面端**落到哪里**,由注册处自己声明,
// 而不是事后在文档里盘点。
//
// 为什么要有它:桌面端是唯一主形态之后,「命令能跑」不再等于「有落点」。历史上
// `/context all`、`/cache`、`/usage` 这类命令一直只有文本输出(报告进会话流),
// 而验收要的是「从固定字段读出数字」—— 文本比对既不可断言、也没法截图。反过来说,
// 命令面板本身(`InputBar` 的 `/` 提示 + 逐级选项)是**合格的落点**之一,所以需要
// 三档区分,而不是「有没有按钮」这一个布尔量。
//
// 口径见 docs/CLIENT_STRATEGY.md(形态边界 + 入口矩阵)。本文只提供类型与语义:
//
//   - `panel`        专门面板/区块(设置分区、侧栏面板等):需 `View`(组件名),`Section` 可选
//   - `view`         专门视图(会话流内的结构化展示等):需 `View`
//   - `command-only` **只**经命令面板可达:必须写明 `Why`(为什么不需要可视化)
//
// 零值(`Kind == ""`)= **不是入口**(例如纯模型侧工具,它的"界面"就是会话流本身)。
// 契约测试(tests/desktop_entry_guard_test.go)会拿注册面与它对齐,漏声明或漏实现即红。
package sdk

// DesktopKind 桌面端落点档。
type DesktopKind string

const (
	// DesktopPanel 专门面板/区块:用户能看见并操作的表单/列表式界面。
	DesktopPanel DesktopKind = "panel"
	// DesktopView 专门视图:会话流之外或之内的结构化展示(表格、卡片、树)。
	DesktopView DesktopKind = "view"
	// DesktopCommandOnly 只经命令面板可达;`Why` 必须写清为什么这样够用。
	DesktopCommandOnly DesktopKind = "command-only"
)

// DesktopEntry 一个能力在桌面端的入口声明。
//
// Capability 是**能力的稳定标识**(kebab-case,如 "context-breakdown"),不是命令名 ——
// 同一个能力可能同时有命令与视图(例:`/context` 命令 + 诊断视图)。
type DesktopEntry struct {
	// Capability 能力标识(面板/契约测试/文档矩阵共用同一个名字)。
	Capability string
	// Kind 落点档;零值 = 不是用户入口。
	Kind DesktopKind
	// View 承载它的组件名(web-src/src/components 下的 .vue 文件名,不含扩展名)。
	// panel/view 必填;command-only 可空。
	View string
	// Section 设置面板内的分区 id(panel 独占;其它档可空)。
	Section string
	// Why command-only 的理由;其它档忽略。
	Why string
	// Pending 落点已定、组件未落地(交付中)。契约测试对 Pending 项暂不要求组件存在,
	// 但会把它列进「待落地」清单并要求逐个转正 —— 防止「声明了就当做了」。
	Pending bool
}
