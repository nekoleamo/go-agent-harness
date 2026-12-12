package sdk

// CommandSpec 一条用户命令(斜杠命令,如 /jobs list)。
// Name 不带斜杠;Run 收到除命令名外的参数(如 ["list"])。
// 插件在 Start 中向 ctx.commands 注册;TUI 提示列表与分发均来自注册表,
// 新增插件命令自动进入提示,卸载随 Disposer 撤销。
type CommandSpec struct {
	Name  string // 命令名(不含 /)
	Usage string // 完整用法(如 "/jobs list|output|kill")
	Desc  string // 一句话说明(提示列表展示)
	// Run 执行;返回输出文本(可多行,由 TUI 显示为 meta 行)与错误。
	Run func(args []string) (string, error)
	// TimeoutMs 外部命令执行/枚举选项 RPC 超时(毫秒,M14 外部命令桥);0 = 宿主全局默认。
	TimeoutMs int64
	// Args 参数级联定义(交互式选择器):每级为枚举级(Options)或自由级
	// (FreeArgs,需手动输入)之一;picked 为【命令名 + 前几级已选值】的切片,
	// 即 picked[0] 恒为命令名、picked[1] 为第一级值、picked[2] 为第二级值……
	// (运行时动态求值,
	// 如插件/任务列表)。枚举选完 → 下一级;自由级 → 断点回输入框补参
	// (提示继续输入);无定义级 → 直接执行。零值 = 无参数级。
	Args []ArgLevel
	// Desktop 桌面端入口声明(P7c,见 sdk/desktop.go):命令"能跑"不自动等于"有落点",
	// 面板/视图这类结构化落点要在这里声明,契约测试会拿注册面与它对齐。
	Desktop DesktopEntry `json:"-"`
}

// ArgLevel 一级参数定义:枚举(可选项)或自由(需手动输入,选择器断点)。
// 同一级只有一个生效:Options 非空用枚举;否则 FreeArgs 非空提示手动输入;
// 两者皆空 = 无定义(该路径直接执行)。
// 自由参数(FreeArgs 返回多个名)语义 = **逐级输入序列**(如 /provider set 的
// baseUrl/apiKey/model?):每 Enter 确认一个值并提示下一参数;名尾 '?' = 可选参数
// (须为序列最后一项,空回车跳过);单个名保持一次性断点输入(旧行为)。
type ArgLevel struct {
	// Options 枚举选项(可空:该级非枚举);picked 见 CommandSpec.Args 说明
	// (picked[0]=命令名,picked[1..]=前几级值)。
	Options func(picked []string) []Option
	// FreeArgs 自由参数名列表(可空);picked 同(见 CommandSpec.Args)。
	// 非空 = 用户需手动输入这些参数;返回多个名 = 逐级输入序列(每 Enter 确认一个)。
	FreeArgs func(picked []string) []string
}

// Option 交互式选择器的一个选项(Value 为填入命令行的值,Desc 为说明)。
type Option struct {
	Value string
	Desc  string
}

// CommandRegistry 服务(ctx.commands):斜杠命令注册表(单一事实源)。
// 实现:plugins/host/host-commands(base bundle,先于依赖者启动)。
type CommandRegistry interface {
	// Register 注册命令,返回撤销 Disposer。同名冲突拒绝并返回错误(非静默)。
	Register(spec CommandSpec) (Disposer, error)
	// List 全部已注册命令(注册顺序,稳定)。
	List() []CommandSpec
	// Get 取回单个命令。
	Get(name string) (CommandSpec, bool)
}
