// 会话事件与 SessionLog 服务(对齐设计 §9:会话日志 = 追加式事件流,不变量“模型可见即已记录”)。
package sdk

import (
	"context"
	"strings"
	"time"
)

// SessionEventName 会话事件的订阅名(单一事实源):id 空 = 当前主会话(沿用 EventSession,
// 既有订阅方无需改动);id 非空 = 「session/event/<id>」。
//
// 为何用**事件名**而不是给载荷打标:SessionEvent 是全仓公共载荷类型(轨迹/导出/遥测/
// ACP 都在消费),包一层带 id 的载荷会逐个改消费方。而事件总线本来就按名路由,
// 且一个 SSE 连接只订阅一个会话 ⇒ 帧里的 seq 仍单值,Last-Event-ID 语义不变。
// 多会话**合并**订阅(同一连接看多个会话)是后续能力,届时才需要复合 id。
func SessionEventName(id string) string {
	if id == "" {
		return EventSession
	}
	return EventSessionPrefix + id
}

// SessionIDFromEventName 从会话事件名反解会话 id(主会话 ⇒ "")。
//
// 为什么需要它(2026-10-21):会话事件通道是**按会话命名**的("session/event/<id>"),
// 而订阅方拿到的只是事件名 —— 想"按会话归位"就得能反解。
//
// 用法:订阅 sdk.EventSession 后,从 ev.Name 反解出是哪个会话的事件;
// 反解不出来(不是会话事件名)⇒ 返回 "" 且 ok=false(**不**当成主会话 ——
// 把别的通道当成主会话会让多会话并行时归错位)。
func SessionIDFromEventName(name string) (string, bool) {
	if name == EventSession {
		return "", true
	}
	if strings.HasPrefix(name, EventSessionPrefix) {
		return strings.TrimPrefix(name, EventSessionPrefix), true
	}
	return "", false
}

// 持久会话事件 Kind(对齐 dsh 轮次流程的事件域)。
const (
	// EventSession 广播:每次会话事件 Append 后发出(UI/遥测实时订阅;对齐 dsh session/event)。
	EventSession = "session/event"
	// EventSessionPrefix 非主会话的事件名前缀(见 SessionEventName)。
	EventSessionPrefix    = "session/event/"
	EventTurnStart        = "turn/start"
	EventTurnEnd          = "turn/end"
	EventStepStart        = "step/start"
	EventStepEnd          = "step/end"
	EventUserMessage      = "user/message"
	EventAssistantChunk   = "assistant/chunk"
	EventAssistantMessage = "assistant/message"
	EventToolCall         = "tool/call"
	EventToolResult       = "tool/result"
	// EventSummary 滚动摘要事件(M6.5):载荷为 sdk.RollingSummary(旧日志是纯字符串);
	// 原始消息事件保留在日志(留盘完整)。**不要**与 sdk.SessionSummary 混了 ——
	// 那是"会话概述"(给列表/分支 gist 看,绝不进提示词),本事件是"滚动的上下文摘要"。
	EventSummary = "session/summary"
	// EventUsage 每轮 LLM 请求完成后的 token 消耗(M):载荷为 sdk.UsageEvent(模型名 + Usage);
	// agent-loop 每轮记录(同日志留盘),host-usage-stats 订阅累计为会话级统计。
	EventUsage       = "session/usage"
	EventAgentStatus = "agent/status"
	EventAgentError  = "agent/error"
	// EventUsageWindow 当前模型上下文窗口快照(载荷 int,单位 token;0 = 未知)。
	// 由 host-usage-stats 在每次 usage 事件后广播:窗口解析链(context_window 配置 > 按模型名
	// 前缀覆盖 > 错误驱动学习 > 内置表)只在那里;消费方(压缩阈值按窗口比例派生)在**运行期**
	// 取这个值,而非 Start 期 Inject 服务 —— 服务在装配顺序上拿不到(bundle 里 host-session-log
	// 排在 host-usage-stats 之前,Provide/Inject 无晚绑定)。
	EventUsageWindow = "usage/window"
	// EventJobDone 后台任务终态事件(host-jobs 终态 done/failed/killed 发出;载荷 *sdk.JobDoneEvent)。
	// 订阅方可主动通知(Web 推送)或触发联动;output/result 经 ctx.jobs.Output 取回,不进载荷。
	EventJobDone = "job/done"
	// EventDocOpen 文档预览意图事件(D 组文档预览):载荷 sdk.DocOpenEvent{Path, Page, Sheet}。
	// 模型 doc_open 工具 / `/preview` 命令发出,各端 UI(TUI/Web)订阅后本地打开预览——
	// 对齐既有交互事件化先例(confirm/question requested↔resolved):只读观察面 + 各端 presenter。
	EventDocOpen = "doc/open"
	// EventFileChange 文件改动事件(S-P1-1 变更审查面):载荷 FileChangeEvent。
	// 工具写盘成功后由工具自身追加(经 ctx.sessions):审计信息属会话事实 → 落账本 + 广播,
	// 三端(TUI/Web/headless)与断线重放同源同全。
	// 纪律:diff 来自**捕获的写操作**(写盘前后自取),不伪造 git HEAD、不读 git 工作区 ——
	// 工作区无 git 仓库时同样可用,也不会把用户未提交的改动混进来。
	EventFileChange = "file/change"
	// EventDiffOpen 变更审查意图(S-P1-1):`/diff [路径]` 命令发出。
	// 载荷 DiffOpenEvent:Path 空 = 只请求打开审查视图(清单);Path 非空 = 定位到该文件。
	// TUI 订阅后弹 pager 浮层,Web 订阅后切到变更视图 —— 命令不解锁任何能力,只表达意图。
	EventDiffOpen = "diff/open"
	// EventRoleSwitch 角色切换事实(R-3):载荷 RoleSwitchEvent。
	// 为什么落账本:切换角色**不换会话**(回合历史与工作区都不动),但系统提示被整段换掉 ——
	// 同一份历史里会共存多个人格的产出。自由切换是需求(不阻止),但会话记录里要有痕,
	// 否则重看会话/`/recap` 时看不出「这段话是哪个人格写的」。
	EventRoleSwitch = "role/switch"
	// EventBranchNote 分支备注(C4 写侧,2026-10-24):载荷 BranchNote。
	//
	// 为什么需要:会话分支(/fork)是**平行世界** —— 从子分支切回祖先会话时,祖先对那段
	// 工作一无所知(两边的 jsonl 各写各的),于是“主线记得那次尝试”这件事在结构上缺失。
	// 本事件由 host-cwd-sessions 在**从后代切回祖先**时追加到目标会话,投影里渲染成一条
	// system 消息 ⇒ 模型下一轮就知道分支做了什么。
	//
	// 纪律:文本来自**已缓存的概述/预览**(SessionInfo.Summary → Preview),绝不在这里调模型
	// (切会话是高频交互,调模型的开销不可接受);同一个分支只注入一次(同 From+Text 去重)。
	EventBranchNote = "branch/note"
)

// EventToolProgress 工具执行的**中间输出**(2026-10-20 优化批次 C1)。
//
// 为什么需要:一个跑 3 分钟的构建,界面上只有一个转圈 —— 用户不知道它在动、在等什么、
// 是不是卡住了。而"取消"按钮在那 3 分钟里看上去也像失灵。
//
// **它是"瞬时会话事件"**:走该会话的事件通道(界面据此按会话归位,不必各自实现归属过滤),
// 但**不落盘**(见 SessionBroadcaster)—— 进度是过程不是事实,进日志会灌满会话文件、
// 重放时再吐一遍,还污染 token 预算。
//
// 载荷 sdk.ToolProgressEvent:CallID/Name/Chunk(增量文本)/Seq(同一调用内递增)/Session。
// Seq 恒为 0(未落盘 ⇒ 不占序号):界面据此把它与"有编号的历史事件"区分开。
const EventToolProgress = "tool/progress"

// FileChangeEvent 一次文件改动事实(EventFileChange 载荷)。
// 一次工具调用产生一条;同一文件多次改动 = 多条事件(审查视图按路径聚合)。
type FileChangeEvent struct {
	Path string `json:"path"`           // 写入目标(绝对路径;运行时定位用)
	Rel  string `json:"rel,omitempty"`  // 相对工作区路径(展示/聚合主键;取不到回退 Path)
	Op   string `json:"op"`             // write|append|edit
	Tool string `json:"tool,omitempty"` // 工具名(file_write/file_append/file_edit)

	Added   int  `json:"added"`             // 新增行数
	Removed int  `json:"removed"`           // 删除行数
	Created bool `json:"created,omitempty"` // 目标原不存在(新建文件)
	Binary  bool `json:"binary,omitempty"`  // 二进制/无逐行 diff(只记统计)
	Bytes   int  `json:"bytes,omitempty"`   // 写后文件字节数

	// Diff unified diff 正文(无文件头,从 @@ 起;Binary 或超预算时为空/截断)
	Diff      string `json:"diff,omitempty"`
	Truncated bool   `json:"truncated,omitempty"` // Diff 超预算已截断
	Coarse    bool   `json:"coarse,omitempty"`    // 差异段过大 → 整段替换(未逐行对齐)
}

// BranchNote 分支备注(EventBranchNote 载荷):一条分支的进展回到祖先会话时的一句话。
//
// From 是**分支会话 id**(空 = 主会话,理论上不会出现:根不可能是别人的后代);
// FromName 是注入当时的显示名快照(分支可能随后被改名/删除,展示端不该反查);
// Text 是**已缓存**的一句话概述(Summary 优先、退回首条提问),不是新生成的。
type BranchNote struct {
	From     string `json:"from,omitempty"`
	FromName string `json:"from_name,omitempty"`
	Text     string `json:"text,omitempty"`
	At       int64  `json:"at,omitempty"`
}

// RoleSwitchEvent 一次角色切换事实(EventRoleSwitch 载荷),只记「切成了谁」。
// ID 空 = 回到基线(停用所有角色);Name 是**切换当时**的显示名快照 —— 角色可能随后被改名/
// 删除,展示端不该反查磁盘补名(那会显示成与切换当时不符的名字)。
type RoleSwitchEvent struct {
	ID   string `json:"id,omitempty"`   // 切换后的角色 ID(空 = 基线)
	Name string `json:"name,omitempty"` // 切换后的显示名(快照)
	Prev string `json:"prev,omitempty"` // 切换前的角色 ID(空 = 之前是基线)
}

// DiffOpenEvent 变更审查意图载荷(EventDiffOpen)。
type DiffOpenEvent struct {
	Path      string `json:"path,omitempty"`      // 定位到的文件(空 = 只打开清单视图)
	Title     string `json:"title,omitempty"`     // 呈现端标题(已含文件名的短标题)
	Diff      string `json:"diff,omitempty"`      // 逐行 patch 文本(命令按预算截断后的成品)
	Added     int    `json:"added,omitempty"`     // 命中文件累计新增行数
	Removed   int    `json:"removed,omitempty"`   // 命中文件累计删除行数
	Changes   int    `json:"changes,omitempty"`   // 命中文件的改动条数
	Truncated bool   `json:"truncated,omitempty"` // Diff 被截断(呈现端需明示)
}

// FileChangeFrom 从事件载荷取 FileChangeEvent(值/指针兼容;取不到返回 false)。
func FileChangeFrom(payload any) (FileChangeEvent, bool) {
	switch p := payload.(type) {
	case FileChangeEvent:
		return p, true
	case *FileChangeEvent:
		if p != nil {
			return *p, true
		}
	}
	return FileChangeEvent{}, false
}

// DocOpenEvent 文档预览意图载荷(EventDocOpen)。
type DocOpenEvent struct {
	Path  string `json:"path"`
	Page  int    `json:"page,omitempty"`
	Sheet int    `json:"sheet,omitempty"`
}

// SessionEvent 是追加到会话日志的持久事实。
type SessionEvent struct {
	Kind    string
	Seq     uint64
	Payload any
	TS      time.Time
}

// RollingSummary 滚动摘要事件载荷(session/summary)。
//
// 为什么从"纯字符串"改成结构体(2026-10-21 优化批次 E):
//
//  1. **Until(覆盖水位)**:本次折叠真正覆盖到的事件下标。旧实现里没有它 ⇒ 重启后
//     恢复水位只能拿"摘要事件自己的下标"顶替 —— 而摘要事件是**追加在日志末尾**的,
//     比真实折叠水位靠后 ⇒ "折叠点之后、摘要事件之前"那段**没被折叠**的事件被一并
//     跳过(实测:8 条消息折叠后重载,投影只剩摘要,最后 3 条凭空消失)。
//  2. **Source(来源)**:extract(抽取式)/llm(模型摘要)。让"这条摘要是谁写的"可查、可诊断。
//
// 旧日志的载荷是纯字符串 ⇒ 读取端必须容忍(见 SummaryText / SummaryUntil)。
//
// ⚠️ 与 SessionSummary(会话概述,落 meta.json 给人看)名字近似但是两件事 ——
// 判据:**会不会进模型的上下文**。会 ⇒ 本类型;不会 ⇒ SessionSummary。对照表见后者。
type RollingSummary struct {
	// Text 累计摘要文本(模型看到的"先前对话"那段)。
	Text string `json:"text"`
	// Until 本次摘要覆盖到的事件下标(-1 = 未知;旧日志无此信息)。
	Until int `json:"until"`
	// Source 摘要来源(extract / llm;空 = 旧格式,按 extract 理解)。
	Source string `json:"source,omitempty"`
}

// 摘要来源(写进 SessionSummary.Source)。
const (
	// SummarySourceExtract 抽取式摘要(逐条截断,零延迟、零成本、确定性)。
	SummarySourceExtract = "extract"
	// SummarySourceLLM 模型摘要(结构化,信息密度高)。
	SummarySourceLLM = "llm"
)

// SummaryText 取摘要文本(兼容旧字符串载荷与新结构体载荷)。
//
// 为什么放在 sdk 而不是各消费方自己判类型:摘要载荷有**两种形态**(旧日志字符串 /
// 新日志结构体),读它的地方有 4 处(host-session-log 投影/回读、token-compress 累计)。
// 各自判类型 = 各自漂移的风险;口径收在一处,新形态上线时只改一处。
func SummaryText(p any) string {
	switch v := p.(type) {
	case string:
		return v
	case RollingSummary:
		return v.Text
	case map[string]any:
		// 未归一化的载荷(某些读取路径没走 internal/sessionevents.NormalizePayload):
		// 认一下 map 形态,免得摘要"读不出来"(投影会静默丢掉整段累计摘要)。
		if t, ok := v["text"].(string); ok {
			return t
		}
	}
	return ""
}

// SummaryUntil 取摘要覆盖水位(旧字符串载荷或未知 ⇒ -1)。
func SummaryUntil(p any) int {
	switch v := p.(type) {
	case RollingSummary:
		return v.Until
	case map[string]any:
		switch n := v["until"].(type) {
		case float64: // json 解码后的数字
			return int(n)
		case int:
			return n
		}
	}
	return -1
}

// UserMessage 用户输入(user/message 载荷)。
type UserMessage struct {
	Content     string
	Attachments []Attachment // 附件(图片视觉/文件引用;Rel 随 jsonl 便携,Path 运行时)
}

// AssistantMessage 助手完整消息(assistant/message 载荷;chunk 事件只携带增量)。
type AssistantMessage struct {
	Content   string
	ToolCalls []ToolCall
}

// ToolCallEvent 工具调用记录(tool/call 载荷)。
type ToolCallEvent struct {
	ID        string
	Name      string
	Arguments string
}

// ToolProgressEvent 工具执行的中间输出(tool/progress 载荷;2026-10-20 C1)。
//
// **不进会话日志**:进度是过程不是事实,落盘会把会话文件灌满、重放时再吐一遍。
// 它只走 UI 通道(与 tool/result 广播同级)。
type ToolProgressEvent struct {
	// CallID 对应的工具调用 id(与 tool/call 的 ID 一致;空 = 无法关联)。
	CallID string
	// Name 工具名(UI 侧据此归位到对应的工具行)。
	Name string
	// Chunk 本次增量文本(可能只有半行;UI 侧需自己拼接)。
	Chunk string
	// Seq 同一调用内的递增序号(UI 侧用它丢弃乱序/重复的块)。
	Seq int
	// Session 归属会话 id(空 = 主会话;与 sdk.UsageEvent.Session 同口径)。
	//
	// 为什么需要:多会话并行时,进度必须落到**对的那一页**——否则 A 会话的命令输出
	// 会刷在 B 页上(与多页签下 usage/命令回显的归属问题同源)。
	Session string
}

// ToolResultEvent 工具结果记录(tool/result 载荷)。
type ToolResultEvent struct {
	CallID  string
	Name    string
	Content string // 序列化后的结果/错误
	Error   string

	// Summary 一行**人话**摘要(展示层用;空串 = 未算或该工具不认识)。
	//
	// 为什么要有它(2026-10-20 优化批次 B1):工具结果是一段 JSON,界面此前直接截断显示
	// —— TUI 给前 160 字符、Web 给前 400 字符。于是 file_read 显示成
	// `{"content":"package main\n\nimport (` —— 一个字也没告诉人"它读了多少行"。
	// 用户要的是**结论**,不是**开销**。
	//
	// 由宿主算好后随事件下发(见 internal/toolsummary):TUI 与 Web 显示**同一句**,
	// 不各写一份实现(两份实现迟早漂移)。旧会话日志没有这个字段 ⇒ 展示层回退到旧的
	// 截断行为(向后兼容,不需要迁移历史数据)。
	Summary string
	// SummaryErr 摘要表示这是一次**失败**(工具把错误写在结果内容里而非错误通道时)。
	//
	// 为什么单独一个字段:内容级错误此前在 TUI 显示成「✓ file_read: {"error":…}」——
	// 给一次失败打绿勾,比"没信息"更误导。模型侧不受影响(仍按原样看到 JSON)。
	SummaryErr bool

	// Data 工具结果的**数据面**(完整原文;空 = 未分流)。
	//
	// 为什么它必须进事件:界面(Web 的「展开全文」)与导出都要原文,而模型只能看
	// Content。落盘后刷新/重连/换端仍可展开(旧日志没有该字段 ⇒ 展示层回落 Content,
	// 向后兼容,不迁移历史数据)。纪律见 sdk.ToolResult.Data 的三条铁律 ——
	// **它永不进模型投影**。
	Data string `json:"Data,omitempty"`

	// OffloadID 原文的磁盘缓存 id(P2-2a;空 = 这份结果没落盘)。
	// 为什么它要进事件:模型侧靠它调 tool_result_page 取回,界面靠它给「取回原文」入口
	// —— 两条路读同一份缓存,不各存一份原文。
	OffloadID string `json:"OffloadID,omitempty"`
}

// SessionLog 服务(ctx.sessions):追加事件 + 投影模型历史。
// 投影不变量:derive 出的消息必须能从日志重建(即模型可见 = 已记录)。
type SessionLog interface {
	Append(ev SessionEvent) error
	// DeriveMessages 从事件日志投影模型可用的历史消息。
	DeriveMessages() []LLMMessage
	// Replay 全量回放事件(供 fork/导出/UI)。
	Replay() []SessionEvent
	// Flush 落盘(内存会话为 no-op)。
	Flush() error

	// SetPath 设置会话落盘路径(jsonl;host-cwd-sessions 按项目 key 调用)。
	SetPath(path string)

	// Load 切换到指定会话:关闭当前落盘文件,清空内存事件,
	// 读入该路径 jsonl 已有事件(容忍坏行)并恢复序号(seq 接续)。
	// 文件不存在 = 空会话(新建);path 空 = 纯内存会话。
	Load(path string) error

	// SetHistory 设置历史注入条数:-1 = 禁止注入;0 = 全部(unlimited);N>0 = 最近 N 条。
	// 对齐设计 §9:history injection(默认 unlimited)。
	SetHistory(n int)

	// RegisterCompressor 注册滚动摘要压缩器与其字符预算(M6.5 拆分后由 token-compress 注入)。
	// budget <= 0 关闭压缩;压缩器在投影超预算时被调用(详见 SessionCompressor)。
	RegisterCompressor(budget int, c SessionCompressor)
}

// SessionBroadcaster 可选能力:把事件**只广播、不落盘**(瞬时过程信号,如工具进度)。
//
// 为什么是可选接口而不是 SessionLog 的方法:SessionLog 的实现遍布宿主与测试替身,
// 给接口加方法是全仓破坏性改动;而"广播但不落盘"只有真实日志需要。
//
// 用途(2026-10-20 C1):工具执行中的增量输出。它必须与该会话的其它事件**同通道**
// (界面据此按会话归位),又不能进日志 ⇒ 专走这条广播。
type SessionBroadcaster interface {
	BroadcastTransient(ev SessionEvent) error
}

// SessionLogs 服务(ctx.sessionLogs,host-session-log 提供):按**落盘路径**取/建
// **互不相干的会话日志实例**(每会话一个 Log),供“多会话并行”使用。
//
// 为何需要第二个来源:ctx.sessions 是**单例**,SetPath/Load 是「切换」语义 ——
// 两个会话同时跑回合时它们会争同一份内存事件与文件句柄(追加与投影互相交错)。
// 这里给每个路径一份独立 Log(各自的事件序列、seq、压缩水位、文件句柄),
// 同一路径重复 Acquire 复用同一实例(引用计数),Release 归零即 Flush+Close 移出表。
type SessionLogs interface {
	// Acquire 取(必要时建)该路径的会话日志实例并 +1 引用;文件不存在 = 空会话。
	// id 是会话标识(广播事件名用,见 SessionEventName)——由调用方(cwd-sessions)给,
	// 不做「从文件名反推」:项目 key 本身含 '-',反推不可靠。
	// 返回 error 时**不入表**(权限/IO 失败等),调用方必须显式失败,不得回落成空会话。
	Acquire(path, id string) (SessionLog, error)
	// Release 归还一次引用;归零时落盘并从表里移除(空闲会话不留内存副本)。
	// 未持有的路径 = no-op(幂等)。
	Release(path string)
	// Active 当前持有实例的路径(排序;诊断与多窗口展示用)。
	Active() []string
}

// SessionDir 服务(ctx.sessionDir,host-cwd-sessions 提供):按**会话 id** 取会话日志。
// 为什么要这层:会话 id → 落盘文件名的映射(以及 id 的合法性校验、防路径穿越)是
// host-cwd-sessions 的唯一事实源,不该被别的插件复制一份。
type SessionDir interface {
	// Acquire 取该 id 的会话日志。**id 空 = 当前主会话**,直接返回 ctx.sessions 单例
	// (不计数、不新建)—— 这是向后兼容的关键:未带 id 的请求行为逐字不变。
	// id 非空时按 <key>-<id>.jsonl 取/建独立实例(同一 id 复用同一实例)。
	Acquire(id string) (SessionLog, error)
	// Release 归还(仅对 id 非空且曾 Acquire 的会话生效;其余 no-op)。
	Release(id string)
	// Active 当前被占用的**非当前**会话 id(排序;诊断与展示用)。
	Active() []string
	// Spawn 新建一个**独立**会话(落一个空会话文件)且**不动当前会话**,返回新 id。
	// 给「多窗口各开各的」用 —— CwdSessions.New 会把当前会话切走,不适合。
	Spawn() (string, error)
}

// BusyMarker 会话日志的「此刻有回合在写我」标记(**可选**实现;host-session-log 的 Log 提供)。
//
// 为什么需要:当前打开的会话用的是 **ctx.sessions 单例**,而切换会话是对**同一个对象**
// 调 Load(路径/内存事件/seq 一起换)。若此时有回合正在往这个单例上追加,而切换照做,
// 回合的后半截就会写进**新会话的文件** —— 跨会话串写(多窗口已能触发:一个窗口在会话 X
// 跑回合,另一个窗口 /session switch)。
//
// 为什么挂在 Log 对象自己身上(而不是让会话服务去问 agent-loop):
//   - 判定与事实**同源** —— 标记的置位/清理由真正写它的回合做(acquire/release 成对),
//     跨插件再复制一份状态就多一处会漂移的镜像;
//   - 不依赖插件注入顺序(两个插件互不依赖,谁先 Start 不定,晚到的服务无法回填已注入的变量)。
//
// 消费者:host-cwd-sessions 的 Open/Delete/Switch* —— 有回合在写当前会话时**显式拒绝**
// 切走,并说明原因(不静默改、不半途切换)。
type BusyMarker interface {
	// MarkBusy 标记有回合在写(计数式:同会话并发持锁由 keyedMutex 保证不会发生,
	// 这里仍用计数而非布尔,免得将来有重叠持有时提前解除)。
	MarkBusy()
	// MarkIdle 撤销一次 MarkBusy。
	MarkIdle()
	// IsBusy 当前是否有回合在写。
	IsBusy() bool
}

// 会话上下文:把「这次调用属于哪个会话」沿调用链传下去。
//
// 为什么走 context 而不是给每个接口加参数:确认/提问的呈现入口
// (sdk.ConfirmPresenter.Present / sdk.QuestionPresenter.PresentQuestion)是三端融合的
// **公共签名**,加参数会破坏所有实现与外部插件;而"这次调用属于哪个会话"本来就是沿
// 调用链流动的环境信息 —— 与 ctx 取消、deadline 同类。
//
// 谁写:host-agent-loop 在回合入口给 runCtx 注入(归一后取**对外**会话 id,前端要与
// 会话列表对得上);谁读:web 的审批/提问服务给推送帧填 Session,前端据此决定弹层归哪个会话。
func WithSessionContext(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, sessionCtxKey{}, id)
}

// SessionFromContext 取当前调用所属会话 id(未注入 = 空 = 主会话)。
func SessionFromContext(ctx context.Context) string {
	v, _ := ctx.Value(sessionCtxKey{}).(string)
	return v
}

type sessionCtxKey struct{}

// SessionPrefs 一个会话的偏好(角色/模型/思考/沙箱/审批)。
//
// 语义:**空串 = 该会话没单独设 = 跟随全局当前值**(不是"空值/关")。这个约定让老会话零迁移,
// 也让"全局改一次,所有没单独设过的会话跟着变"成为默认行为。
// 存放在会话元数据里(host-cwd-sessions),所以切回历史会话、刷新、重开进程都还在。
type SessionPrefs struct {
	Role     string `json:"role,omitempty"`
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
	Sandbox  string `json:"sandbox,omitempty"`
	Approval string `json:"approval,omitempty"`
}

// ResolvedPrefs 会话偏好的**生效值** + 每项的来源(供 UI 标注"跟随全局"还是"本页签独立")。
type ResolvedPrefs struct {
	Role     string
	Model    string
	Thinking string
	Sandbox  string
	Approval string
	// FromSession 哪些项是这个会话自己设的(其余为跟随全局)。
	FromSession map[string]bool
}

// Session 视为"该会话显式设置"的键名集合。
func (p ResolvedPrefs) FromSessionOf(key string) bool { return p.FromSession[key] }

// ResolveSessionPrefs 会话级偏好的**统一回落**:会话没设的项用全局当前值。
//
// 为什么放 sdk 纯函数而不是各处各判:模型/思考、沙箱/审批、角色三处消费点都要回落,
// 各写一份必然漂(而且漂了很难发现:表现是"某个页签的模型莫名变了")。
// 全局值由调用方填(它们的来源各自不同:prefs / provider.yaml / roles 偏好)。
func ResolveSessionPrefs(session, global SessionPrefs) ResolvedPrefs {
	pick := func(key, s, g string) (string, bool) {
		if s != "" {
			return s, true
		}
		return g, false
	}
	out := ResolvedPrefs{FromSession: map[string]bool{}}
	out.Role, out.FromSession["role"] = pick("role", session.Role, global.Role)
	out.Model, out.FromSession["model"] = pick("model", session.Model, global.Model)
	out.Thinking, out.FromSession["thinking"] = pick("thinking", session.Thinking, global.Thinking)
	out.Sandbox, out.FromSession["sandbox"] = pick("sandbox", session.Sandbox, global.Sandbox)
	out.Approval, out.FromSession["approval"] = pick("approval", session.Approval, global.Approval)
	return out
}

// SessionRoles 可选扩展(ctx.roles 实现者):该会话用的角色(空 = 跟随全局当前角色)。
//
// 为什么需要:多会话(页签)并行时,一个进程只有一个"当前角色",于是所有会话会被同一个人格
// 接管 —— 页签 A 选"代码评审"、B 选"数据分析"时,B 也会被代码评审的语气与工具清单支配。
// 存储在会话元数据里,所以恢复对话(切回历史会话)拿到的就是当时的角色。
type SessionRoles interface {
	// RoleForSession 会话 id(空 = 主会话)显式设置的角色;空串 = 该会话跟随全局当前角色。
	RoleForSession(sessionID string) string
	// Get 角色定义(宿主复用 ctx.roles 的同一份,不重复解析)。
	// 消费方(如系统提示判断"是否注入全局指令")不该为此再拿整个 RoleService。
	Get(id string) (RoleSpec, bool)
}

// SessionPrefsSource 可选扩展(ctx.cwdSessions 实现者):读某个会话显式设置过的偏好。
//
// 为什么是窄接口而不是加进 CwdSessions 主接口:主接口是宿主↔宿主服务的契约,
// 加方法会破坏所有实现(包括外部实现);而"读会话偏好"只有少数消费方需要。
// 返回**原始值**(某项空 = 该会话没设 = 跟随全局),回落统一走 ResolveSessionPrefs。
type SessionPrefsSource interface {
	SessionPrefsOf(sessionID string) SessionPrefs
}

// SessionCompressor 滚动摘要引擎(M6.5 拆出 token-compress;仅消费 SessionEvent,零内部状态)。
// host-session-log 在投影超预算时回调 Fold;引擎折叠事件流最旧块为累计摘要,
// 每折一块调用 summary 回调持久化 session/summary 事件;host 据此推进水位(投影跳过已压缩块)。
type SessionCompressor interface {
	// Fold 折叠 evs 中水位后的最旧块(不得越过最后一个用户轮),
	// 直至估算投影回预算内或无可折叠;返回已被摘要覆盖的最大事件索引(水位)。
	// watermark -1 表示尚未压缩;summary 回调幂等可多次调用。
	//
	// summary 回调收到的是**结构化摘要**(sdk.RollingSummary):文本 + 覆盖水位 + 来源。
	// 覆盖水位是必需的 —— 宿主要靠它精确恢复折叠水位(见 sdk.SessionSummary.Until 的说明)。
	Fold(evs []SessionEvent, watermark int, budget int, summary func(RollingSummary)) int
}

// SessionSummaryUpgrader 可选能力(host-session-log 实现):把**最新一条**滚动摘要
// 换成更高质量的版本(锁内原子)。
//
// 为什么需要它(2026-10-21 批次 D4):折叠发生在**会话日志锁内**,不能就地调模型
// (会把锁按住几秒,拖住整个会话的写入)⇒ 模型摘要只能**事后异步**补写。
// 而“事后补写”必须**原子**:补写期间可能又折叠了一次 —— 那时若仍把旧范围的摘要
// 写进去,投影会回退到**更旧**的摘要(丢掉刚折进去的那一段)。
// 乐观锁口径:只有当“当前最新摘要 == 调用方看到的那条”时才替换,否则调用方放弃
// (确定性的回退:保持抽取式摘要)。
type SessionSummaryUpgrader interface {
	// UpgradeSummary 把最新一条摘要的文本换成 text(来源标为 source);
	// 当前最新摘要 != expected 时返回 false(期间又折叠了,调用方应放弃)。
	UpgradeSummary(expected string, text string, source string) (bool, error)
}

// SessionSummarizer 可选能力(ctx.sessionSummarizer):把折叠出来的历史**摘要成结构化文本**。
//
// 为什么是接口而不是把模型调用写死在压缩引擎里(对照 pi/dsh/Codex 的做法:
// **压缩策略可替换**是扩展点):默认实现 = 抽取式(零延迟、零成本、确定性);
// 模型实现信息密度高(记“改过哪些文件 / 什么决定 / 未完成什么”),但**必须可回退**
// —— 模型不可用/超时/解析失败时,调用方保持抽取式摘要,不许让回合失败。
type SessionSummarizer interface {
	// Summarize 把「已有累计摘要 + 本次新折叠的片段」合并成**一份新的累计摘要**
	// (完整替换,不是追加)。失败必须返回 error —— 调用方据此保持原摘要。
	Summarize(ctx context.Context, in SummaryRequest) (string, error)
}

// SummaryRequest 交给摘要器的事实。
type SummaryRequest struct {
	// Prev 之前的累计摘要(可空 = 首次折叠)。
	Prev string
	// Seg 本次新折叠进来的片段(**原始内容**转述,不是抽取式截断版)。
	Seg string
	// MaxChars 输出上限(rune);实现应自行截断到上限内。
	MaxChars int
}

// BudgetPlanner 可选接口:压缩器不只“按预算折”,还能按**真实上下文占用**裁量本轮预算。
// host-session-log 每次投影前调用 Plan(未实现则退回 RegisterCompressor 的固定字符预算)。
// 为何需要:字符预算与模型窗口没有对应关系(实测语料约 2.8 字符/token,固定 40960 字符在
// 200K 窗口上约 7% 使用率就开始丢细节);而 token 占用有实测来源(session/usage 的
// PromptTokens),按窗口比例定阈值才准。
type BudgetPlanner interface {
	Plan(in CompressInput) CompressDecision
}

// CompressInput 交给压缩器的观测事实(策略不在这里:值全由 host-session-log 给出)。
type CompressInput struct {
	// LastPromptTokens 最近一次请求的实测 prompt token(0 = 尚无用量事件)。
	LastPromptTokens int
	// LastProjectChars 那次请求投影的字符数。与 LastPromptTokens 配套 ⇒ 两者之差即
	// 固定开销(系统提示 + 工具 schema)的占用,不必单独估算。
	LastProjectChars int
	// Window 最近一次请求时的模型上下文窗口(token;0 = 未知;经 usage/window 事件下发)。
	Window int
	// ProjectChars 当前投影字符数(这一次要发出去的历史部分)。
	ProjectChars int
	// Overflow 模型端点已报超窗(宿主经 sdk.IsContextOverflowError 判定)。
	// 置位时策略层必须**强制**给出压缩量 —— 不能再沿用“估算未到阈值 ⇒ 本轮不压”
	// (端点已经拒了,估算准不准不再重要),并且要留滞回余量:折到恰好阈值会下一轮
	// 立刻再撞线(估算本来就偏乐观)。
	Overflow bool
}

// CompressDecision 压缩器给出的本轮处置。
type CompressDecision struct {
	// BudgetChars 本轮投影字符预算(<=0 = 本轮不压)。
	BudgetChars int
	// TrimChars 折叠后投影仍超此字符数时,由宿主截断**最旧的工具结果**(<=0 = 不截断)。
	// 用途:水位不得越过最后一个用户轮,长单轮(一轮内几十次工具调用)只能这样收。
	TrimChars int
}

// ForkPoint 会话历史中可作分支点的用户消息(seq + 摘要;供 /fork 定位与 /tree 展示)。
type ForkPoint struct {
	Seq  uint64
	Text string
}

// ForkNode 分支树节点:派生会话与来源(父会话 id + 父分支点 seq;seq 0 = 全量克隆)。
type ForkNode struct {
	ID        string // 会话 id(空 = 主会话)
	Parent    string // 父会话 id(空 = 根)
	ParentSeq uint64 // 父会话分支点 seq(0 = 克隆全量)
}

// MemoryService 服务(ctx.memory,host-memory 提供):跨会话记忆的读改(M1 手动)。
//
// 为什么用 `[]string` 而不是结构体:记忆条目是 internal/memory 的类型,sdk 不该依赖
// internal —— 展示行由实现侧拼好(带序号与来源标注),调用方只负责显示。
// 语义边界:写入**必须经用户显式发起**(自动写入记忆 = 静默提权,见 host-memory 注释)。
type MemoryService interface {
	// Enabled 注入是否开启(一键关闭后不再进系统提示)。
	Enabled() bool
	// SetEnabled 设置开关,返回新状态。
	SetEnabled(on bool) bool
	// Budget 注入预算(字节;超出按时间倒序丢最旧)。
	Budget() int
	// Add 手工加一条到用户级记忆(source 空 = 手工写,无来源可追溯)。
	Add(content, source string) error
	// List 用户级记忆的展示行(**新的在前**),每行带序号与来源标注。
	List() []string
	// Remove 按 List 的序号删一条(1 起),返回被删的展示行。
	Remove(index int) (string, error)
	// RemoveBySource 按来源会话删全部,返回删了几条(0 = 没有来自该来源的记忆)。
	RemoveBySource(source string) (int, error)
}

// MemoryCandidates 可选扩展(由 host-memory 实现):候选池 —— 记忆层 M2 的**前置件**。
//
// 为什么是候选而不是直接写记忆:自动写记忆 = **静默提权**(它长期影响后续每次对话)。
// M2(自动提取)开工前必须先有「候选 + 批量确认 + 限流」三件事,本接口就是它们的落点。
// 纪律:**候选永不进上下文**(物理上不在记忆文件里),没有任何自动产出候选的路径 ——
// 自动提取是 M2 本体,须等观察到「记忆确实有用」之后再开。
// 不并进 MemoryService 是为了不破坏既有实现(接口加方法 = 破坏性变更)。
type MemoryCandidates interface {
	// ListCandidates 候选展示行(新的在前,与 List 同一种行格式)。
	ListCandidates() []string
	// Propose 提一条候选(**不进上下文**);source 空 = 手工提,无来源可追溯。
	// 限流(池子总量 + 当日条数)在此显式报错,不是静默丢弃。
	Propose(content, source string) error
	// AcceptCandidate 把第 index 条转正为记忆(展示序号,新的在前),返回被转正的内容。
	AcceptCandidate(index int) (string, error)
	// RejectCandidate 驳回第 index 条(丢弃,不进记忆),返回被丢的内容。
	RejectCandidate(index int) (string, error)
	// AcceptAllCandidates 一次性转正全部候选,返回转正了几条(任一条失败即停并如实报已转正数)。
	AcceptAllCandidates() (int, error)
	// RejectAllCandidates 清空候选池,返回丢了几条。
	RejectAllCandidates() (int, error)
	// CandidateQuota 候选池用量:已用、总量上限、今日已提、今日上限。
	CandidateQuota() (used, limit, today, todayLimit int)
}

// MemoryProjectScope 可选扩展(由 host-memory 实现):项目级记忆文件的「本文件收录什么」。
//
// 为什么放在服务侧而不是命令侧自己算路径:项目键的**唯一来源**是当前会话的工作区
// (host-memory 的 currentProjectKey)。命令侧再算一次 sdk.ProjectKeyFromCwd() 就会
// 出现「/ws 切换后命令与注入指向两个文件」这类静默错位。
//
// 边界:只存**人要拍板的一句口径**,不自动生成 —— 模型写范围等于又一个静默提权入口。
type MemoryProjectScope interface {
	// ProjectScope 当前项目的收录范围(空 = 没设过,不是错误)。
	ProjectScope() (string, error)
	// SetProjectScope 设置收录范围(text 空 = 清除);没有当前项目时显式报错。
	SetProjectScope(text string) error
}

// MemoryInjectLedger 可选扩展(由 host-memory 实现):**累计**注入账(成本口径)。
//
// 为什么需要它与 LastInject 并存:那个是「上一次注入了什么」,回答不了
// 「这套记忆值不值它的 token」—— 命中几次、平均多少字节、截断几次、分母是多少。
// Routed CL(arXiv 2610.38796)把成本与奖励并列当一等结论,而成本账没有分母就是空话。
//
// 口径约定(实现方与展示方必须一致,否则数字不可比):分母是**请求**不是回合。
type MemoryInjectLedger interface {
	// InjectLedger 当前作用域的累计账(取不到时返回零值快照,不返回错误 —— 它是诊断面)。
	InjectLedger() MemoryInjectLedgerSnapshot
}

// MemoryInjectLedgerSnapshot 累计注入账的快照(只读)。
type MemoryInjectLedgerSnapshot struct {
	Scope        string // 作用域(项目键;空 = 用户级)
	Requests     int    // 组装过的模型请求数(分母)
	Hits         int    // 真的追加了条目的请求数
	Fallbacks    int    // 没查询/关闭/读盘失败(不参与命中率分子)
	TailBytes    int    // 尾部追加字节累计
	TailBytesMax int    // 单次尾部追加峰值
	StableBytes  int    // 最近一次稳定块字节(每请求都付的那笔)
	Truncated    int    // 因预算/topK 截断的请求数
	LastAt       time.Time
	// Line 已渲染好的一行口径描述。
	// 为什么由实现方提供而不是展示方拼:这句话的每个分式都在实现侧定义
	//(命中率的分母是请求、成本 = 稳定块 + 摊薄尾部),两边各拼一遍必然漂移。
	Line string
}

// MemoryProbe 可选扩展(由 host-memory 实现):「如果现在问这句,会注入什么」。
//
// 用途:把「记忆到底好不好使」从一次性人工核对表变成**可复现命令**
// (10 条真实问句逐条跑 probe,命中/未命中/无关三分类)。
// 铁律:probe 的输出**永不进上下文** —— 它只是诊断面。
type MemoryProbe interface {
	Probe(query string) (MemoryProbeResult, error)
}

// MemoryProbeResult 一次试查的结果。
type MemoryProbeResult struct {
	Query     string
	Hits      []MemoryProbeHit
	Total     int      // 相关条目总数(> len(Hits) 说明本次只展示了前几条)
	Terms     []string // 实际参与打分的词
	Ignored   []string // 被丢掉的词(停用词/库里一个都不含)
	Budget    int      // 本次生效的尾部分预算
	Bytes     int      // 预算内选中条目的渲染字节
	Truncated bool     // 预算/topK 造成截断
}

// MemoryProbeHit 一条命中及其判定依据。
type MemoryProbeHit struct {
	Scope    string // user|project|tool
	Score    float64
	Content  string
	Selected bool // 是否被预算选进尾部;false = 分数够但挤不进去
	Stable   bool // 是否已在系统提示的稳定块里(那样尾部不会重复注入)
}

// MemoryFailTrigger 可选扩展(由 host-memory 实现):重复失败触发的观测值。
//
// 为什么单列:它是**纯规则**路径(零模型成本),与提取账本(那是"花了多少钱")不同源,
// 混在一起会让人以为失败触发也要花钱。
type MemoryFailTrigger interface {
	// FailureTriggerStats 返回 (累计观察到的失败次数, 已提候选条数)。
	FailureTriggerStats() (hits, fired int)
}

// MemoryRetrieveStats 可选扩展(由 host-memory 实现):最近一次**自动调取**的观测值。
//
// 为什么不在 MemoryService 上加:那是破坏性变更(接口加方法 = 既有实现全断)。
// 也没有这条观测,用户就分不清三种情况 —— 没记忆、检索没命中、命中但被预算截掉,
// 而它们的下一步动作完全不同。
type MemoryRetrieveStats interface {
	// LastInject 最近一次注入的观测值(未跑过回合时为零值)。
	LastInject() MemoryInjectStats
	// RetrieveMode 当前调取模式(per_step|off|fallback)。
	RetrieveMode() string
}

// MemoryInjectStats 一次注入的观测值(只读快照)。
type MemoryInjectStats struct {
	Query     string    // 本轮用于检索的查询(截断后的)
	Stable    int       // 系统提示稳定块里有几条(记忆的全量视图,与查询无关)
	Items     int       // 本轮**尾部追加**了几条(稳定块里已有的不重复追加)
	Bytes     int       // 实际注入体积
	Total     int       // 相关条目总数(> Items 说明被预算/topK 截断)
	Truncated bool      // 是否发生截断
	At        time.Time // 记录时间
	Mode      string    // per_step|off|fallback(无查询时回退全量)
}

// TurnDigest 一个回合的提取原料(自动生成记忆的输入)。
//
// 只带**这一回合**的内容:跨回合的原料不在这里给,提取器自己按限流决定要不要花这次钱。
type TurnDigest struct {
	SessionID string // 会话 id(空 = 主会话;来源追溯与限流都用它)
	UserText  string // 本回合用户消息(已截断)
	ReplyText string // 助手最终答复(已截断;空 = 本回合没有文本收尾)
}

// MemoryExtractor 可选扩展(由 host-memory 实现):回合结束时的记忆提取入口。
//
// 契约两条:
//   - **必须非阻塞**:实现内部投队列,不得在回合路径上发模型请求(那会给每次收尾加尾延迟);
//   - **失败不得影响回合**:返回值只用于日志,调用方不因此改回合终态。
type MemoryExtractor interface {
	ObserveTurn(ctx context.Context, d TurnDigest) error
}

// MemoryListOptions 记忆列表的筛选条件(命令面 `/memory list` 与 Web 面板共用)。
// 零值 = 全部(新的在前)。为什么放在 sdk:两边都要传同一组条件,各定义一份必然漂移。
type MemoryListOptions struct {
	Kind      string // 只留该类型(preference|convention|decision|pitfall|env)
	AutoOnly  bool   // 只看自动写入的(判据:带 kind 元数据)
	StaleDays int    // 只留超过这么多天的(0 = 不筛)
}

// MemoryCounts 记忆的总量口径(面板与 status 的"过滤中 N/M 条"要用)。
type MemoryCounts struct {
	User    int // 用户级(已排除被取代的)
	Project int // 项目级
	Auto    int // 带类型元数据的条目(自动写入)
	Stale   int // 超过 180 天的条目(不做命中判断,只报年龄)
}

// MemoryFilteredList 可选扩展(由 host-memory 实现):按条件列出记忆。
//
// 与 MemoryService.List 分开的理由:后者是"全部"的稳定形状(老构建照用),
// 过滤是新能力 —— 窄接口按项目惯例加,不改既有接口。
type MemoryFilteredList interface {
	ListFiltered(opt MemoryListOptions) ([]string, error)
	ListProjectFiltered(opt MemoryListOptions) ([]string, error)
	Counts() MemoryCounts
}

// MemoryToolStats 可选扩展:模型自己用 `memory` 工具 remember 的次数(本会话)。
//
// 为什么只报数不做联动:工具已外部化成独立二进制,改它要重跑发行矩阵;
// 而"模型自己记了什么"先能看见就已经解决了"完全不知道"的问题。
type MemoryToolStats interface {
	ModelRememberCount() int
}

// MemoryExtractStats 可选扩展(由 host-memory 实现):提取账本的只读快照。
//
// 为什么必须分开记账:提取成功但没产出、提取**失败**、命中规则闸但被限流,三者的用户
// 动作完全不同(改 prompt / 修配置 / 等额度)。把失败记成"本轮无新事实"就是撒谎。
type MemoryExtractStats interface {
	LastExtract() MemoryExtractSnapshot
	// ExtractEnabled 自动提取是否开启(偏好位 + data 双开关后的有效值)。
	ExtractEnabled() bool
}

// MemoryExtractSnapshot 一次提取的观测值(零值 = 本会话还没触发过)。
type MemoryExtractSnapshot struct {
	At        time.Time
	RuleHit   string // 命中的规则词(空 = 规则闸未命中,没花钱)
	Produced  int    // 模型产出几条
	Written   int    // 直写几条
	Candidate int    // 进候选几条
	Dropped   int    // 丢弃几条(重复/低置信/黑名单)
	Skipped   string // 非空 = 这次没做成:llm|parse|quota|cooldown|disabled
	Err       string // 失败原因(仅诊断;不含用户内容,凭据已拒)
	Model     string // 用的模型(空 = 没发请求)
}

// ForkableSessions 会话树/分支(P4-10;可选实现——host-cwd-sessions)。类型断言发现,
// ctx.cwdSessions 接口不变。分支 = 复制继承历史到点的独立会话文件,继续演进互不影响。
type ForkableSessions interface {
	// ForkAt 从当前会话历史 seq 处派生新会话(继承 seq 及以前的全部事件),
	// 切换过去并从该点继续(新轮次只写新文件);返回新会话 id。
	ForkAt(seq uint64) (string, error)
	// CloneCurrent 复制当前会话全量到新会话文件(同一分支的另一路演进);返回新 id。
	CloneCurrent() (string, error)
	// ForkPoints 某会话文件(空 id = 主会话)的用户消息分支点列表(时间序;seq 供 /fork)。
	ForkPoints(id string) ([]ForkPoint, error)
	// ForkTree 项目会话分支树节点(派生关系:/fork 与 /clone 记录;P5.2-B3)。
	// 返回全部节点(含主会话,Parent 空 = 根);实现不提供时返回空表。
	ForkTree() ([]ForkNode, error)
}

// ReloadableInstructions 指令文件热重载(/reload 等效;可选实现——host-system-prompt 实现)。
// 重读全局/多级项目/附加指令文件,失败保留旧值(错误回滚,免重启生效)。
type ReloadableInstructions interface {
	ReloadInstructions() error
}

// AutoSummaryState 可选扩展(ctx.sessions 实现者):当前会话的投影里是否含
// **自动压缩**产生的滚动摘要。
//
// 为什么需要它(2026-10-20 B3):自动压缩之后上下文占用会**变小**,而模型
// “忘了前面说过什么”恰恰是这时候发生的。标一句“含自动摘要”,用户才知道
// “它看到的已经不是原话了”。
//
// 为什么不放进 ctx.usageStats:统计服务只看用量事件,不知道压缩发生过(那是
// 会话日志的事)——由**组装视图的一方**(TUI/Web)在取统计后按类型断言补上。
//
// 手动 /compact 也产生摘要,但那是用户自己按的 ⇒ 标 “auto” 会误导,故只报自动压缩。
type AutoSummaryState interface {
	// HasAutoSummary 当前投影是否含自动压缩产生的摘要(手动 /compact 不算)。
	HasAutoSummary() bool
}

// CompactService 手动滚动压缩服务(/compact;可选实现——host-session-log 实现,
// 未实现时 TUI 命令提示不可用)。不改变 ctx.sessions 接口(类型断言发现)。
type CompactService interface {
	// Compact 立即以注册预算折叠滚动摘要(不等待投影超限)。prompt 为调用方指示词
	// (token-compress 为抽取式引擎,不消费其内容,仅作记录);返回最新累计摘要文本
	// 与本次被摘要覆盖的事件跨度(0 = 无可折叠/未发生)。
	Compact(prompt string) (summary string, folded int, err error)
}

// OverflowCompactor 溢出兜底压缩(可选实现 —— host-session-log 实现;类型断言发现,
// 与 CompactService 同一“不改变 ctx.sessions 接口”的纪律)。
//
// 与 CompactService 的分工:手动 /compact 是“用户要求的压缩”;这里是“端点已经拒了,
// 必须马上腾地方” —— 不看估算是否到阈值,直接按策略层的应急口径折一次。
// 调用方(host-agent-loop)只在**同一回合第一次**因超窗失败时调用一次,硬上限 1 次,
// 避免与自动压缩/重试形成环。
//
// 未实现时不报错也不假装压过:调用方应把“自动压缩不可用”写进错误文案,让用户知道
// 该自己 /compact。
type OverflowCompactor interface {
	// CompressForOverflow 强制压缩一次;返回本次被摘要覆盖的事件跨度
	// (0 = 无可折叠 —— 例如水位不得越过最后一个用户轮,那种长单轮靠投影层应急截断兜底)。
	CompressForOverflow() (folded int, err error)
}

// UsageEvent 一轮 LLM 请求的 token 消耗(session/usage 载荷):模型名 + Usage。
// 模型名供 host-usage-stats 按内置窗口表解析上下文总量(不同模型窗口差异大,
// 单值默认过粗暴;模型切换后随事件自动更新)。
type UsageEvent struct {
	Model string
	Usage Usage
	// Session 本次消耗归属的会话 id(空 = 主会话/未标注)。
	//
	// 为什么加这个字段:用量统计原先是**一个全局累加器**,而多会话并行下"这条消耗属于哪个
	// 会话"根本无从判断 —— 统计服务只订阅主会话的事件名(非主会话的用量压根收不到),
	// 切会话还会 Reset 把别的会话的数清零。带上归属后,统计才能按会话分桶
	// (多页签各看各的用量)。
	//
	// 兼容:旧日志没有这个字段 = 空 = 归到主会话/全局桶,不报错、不迁移。
	Session string `json:",omitempty"`
}

// SessionInfo 一个会话的元信息(host-cwd-sessions 列表/切换用)。
// ID 空 = 主会话(<key>.jsonl,跨期共享历史);非空 = 切换会话(<key>-<id>.jsonl)。
type SessionInfo struct {
	ID      string // 会话 id(空 = 主会话)
	Path    string // 落盘 jsonl 路径
	Name    string // 显示名(/name 设置;空 = 未命名)
	Preview string // 会话内容省略版(首条用户消息截断;空 = 无内容)
	MTime   int64  // 最后修改时间(unix 秒;0 = 未知/未落盘)
	Frames  int    // 事件条数(-1 = 未统计)

	// 会话级偏好(第一百一十六批):该会话显式设置过的项,空 = 跟随全局。
	// 页签徽标/会话列表据此显示"这个会话有自己的角色/模型",而不必逐个点开。
	SessionRole  string `json:"session_role,omitempty"`
	SessionModel string `json:"session_model,omitempty"`

	// F 组会话体验(DESIGN §14.1 F0/F2/F3):置顶与概述(omitempty 向后兼容)。
	Pinned        bool     `json:",omitempty"` // 是否置顶
	PinnedAt      int64    `json:",omitempty"` // 置顶时间(unix 秒;置顶区按此倒序)
	Summary       string   `json:",omitempty"` // 已生成概述(空 = 未生成)
	SummaryTopics []string `json:",omitempty"` // 主题词(≤3)
	// SummaryCoveredFrames 概述覆盖到的会话帧数(与 Frames 比较判定 stale)
	SummaryCoveredFrames int `json:",omitempty"`
	// SummaryState:ready(覆盖帧数 = 当前帧数)/ stale(已生成但会话又更新)/
	// missing(未生成)/ unavailable(模型不可用)
	SummaryState string `json:",omitempty"`
	// Empty 空会话:一条对话都没有(没发过消息、没落过助手回复),只有建会话时
	// 顺手写下的非对话事件(切角色、改设置)。列表默认不展示这些 —— 见 CwdSessions.Sessions。
	Empty bool `json:",omitempty"`
}

// SessionSummary 会话概述产物(F3:host-session-summary 生成,落 meta.json 缓存)。
//
// ⚠️ 与 RollingSummary(滚动摘要)名字近似但**是两件不同的事**,别混:
//
//	| | RollingSummary | SessionSummary |
//	|---|---|---|
//	| 属于 | 会话**内部**(推理上下文的一部分) | 会话**外面**(列表/选会话用的元数据) |
//	| 谁写 | token-compress 折叠时写进会话事件流 | host-session-summary 写到 meta.json |
//	| 干什么 | 替代被折叠掉的旧消息,叫模型"记得前面聊过什么" | 给人看"这个会话在讲什么" |
//	| 提示词里 | 会出现(投影首条"对先前对话的滚动摘要") | **绝不进**提示词 |
//	| 触发 | 投影超预算时(自动) / `/compact`(手动) | 回合结束后异步 / `/recap` 类入口 |
//
// 判据速记:**会不会进模型的上下文**。会 ⇒ RollingSummary;不会 ⇒ SessionSummary。
type SessionSummary struct {
	Text          string   `json:"text"`
	Topics        []string `json:"topics,omitempty"`
	CoveredFrames int      `json:"covered_frames,omitempty"`
	Model         string   `json:"model,omitempty"`
	TS            int64    `json:"ts,omitempty"`
	InputHash     string   `json:"input_hash,omitempty"`
}

// SessionSummaryService 会话概述服务(ctx.sessionSummary;host-session-summary 提供)。
// 纪律:Summary 会调用模型(**列表请求绝不触发**);force = 忽略缓存重新生成。
type SessionSummaryService interface {
	// Summary 取回/生成指定会话概述(id 空 = 主会话)。
	Summary(ctx context.Context, id string, force bool) (SessionSummary, error)
	// AutoEnabled 「回合后自动生成」是否开启(默认开,可经插件 data 关闭)。
	AutoEnabled() bool
}

// CwdSessions 服务(ctx.cwdSessions):项目级会话(host-cwd-sessions)。
type CwdSessions interface {
	// Current 当前项目会话 key(由 cwd 派生,同项目跨期共享)。
	Current() string
	// Path 当前会话落盘路径。
	Path() string
	// List 列出项目会话 key(按名称;含历史项目)。
	List() []string
	// Sessions 当前项目的会话列表(主会话 + 已切换会话;按最后修改时间倒序)。
	//
	// **只列有过对话的会话**:一条消息都没发过的空会话(启动/新建时建下的文件)不进列表 ——
	// 历史会话列表是"我聊过什么"的账本,不是每次开机的痕迹。哪些算空见 HasConversation。
	Sessions() []SessionInfo
	// Open 切换当前会话:载入 id 对应文件的历史并设为落盘目标。
	// id 空 = 主会话;文件不存在 = 新建会话(空历史,继续从头记)。
	Open(id string) error
	// CurrentSession 当前会话 id(空 = 主会话)。
	CurrentSession() string
	// SetName 设置指定会话显示名(id 空 = 主会话;name 空 = 清除)。
	// 与 Rename 的区别:Rename 只作用于当前会话,本方法按 id 定位(F 组 F3 概述回填标题)。
	SetName(id, name string) error
	// SetSummary 写入指定会话的概述缓存(id 空 = 主会话;供 ctx.sessionSummary 回写)。
	// 概述只落元数据(meta.json),**不落会话 jsonl、不进模型上下文**。
	SetSummary(id string, sum SessionSummary) error
	// SetPinned 置顶/取消置顶指定会话(id 空 = 主会话);幂等。
	// 置顶上限 8(超出返回显式错误,不静默丢弃);置顶项不参与任何自动清理。
	SetPinned(id string, pinned bool) error
	// Rename 设置当前会话显示名(空 = 清除)。名随会话文件持久化,
	// 状态栏/会话列表/切换选择器以名为优先展示,无名称回退 id/主会话。
	Rename(name string) error
	// Delete 删除会话记录(仅删该会话 jsonl 与显示名索引,不动任何目录)。
	// id 空 = 主会话;删除的是当前打开会话时自动切回主会话。
	Delete(id string) error
	// UnrecordProject 删除工作区(项目)使用记录(仅移除 workspaces 记录,
	// 不删除对应文件夹与其中的会话文件)。不存在则幂等成功。
	UnrecordProject(key string) error
	// SessionName 当前会话显示名(空 = 未命名)。
	SessionName() string
	// New 新建会话:生成唯一 id 并 Open,返回新会话 id。
	New() (string, error)
	// SwitchProject 切换当前项目:key = 新项目 key(cwd 派生),重绑后自动新建
	// 空会话(当前上下文与后续记录切到新项目文件;旧项目历史经 List/Sessions 回溯)。
	// 返回新会话 id。key 空 = default。宿主侧需先 os.Chdir(与 SwitchDir 的分工)。
	SwitchProject(key string) (string, error)
	// SwitchDir 切换工作区到真实目录(dir 语义,与 TUI 一致):os.Chdir(dir) →
	// key = ProjectKey(dir) → 重绑并新建空会话;工作区记录以真实 dir 落盘。
	// 目录不可用显式失败(不静默降级)。返回新会话 id。
	SwitchDir(dir string) (string, error)
	// RecentProjects 最近使用工作区(项目)列表,按最近使用时间倒序(TUI /workspace 选择)。
	RecentProjects() []ProjectInfo
}

// ProjectInfo 一条工作区(项目)使用记录:key(cwd 派生)与真实目录、最近使用时间。
type ProjectInfo struct {
	Key string `json:"key"`
	Dir string `json:"dir"`
	TS  int64  `json:"ts"` // 最近使用 unix 秒
}
