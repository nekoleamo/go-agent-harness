// Package hostagentloop 提供 host-agent-loop 插件:ctx.agentLoop 默认 ReAct 循环。
// 轮次流程对齐 dsh:claim input → agent/pre-step → llm/stream → tool/call* → tools 流水线 → turn/end。
// 循环本身是可替换插件(dsh 同语义:agentLoop 是服务,实现可换)。
package hostagentloop

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nekoleamo/go-agent-harness/internal/toolsummary"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// maxStepsDefault 单轮最大 ReAct 迭代缺省值:`0` = 不设上限。
// 由插件 data.max_steps 覆盖:正数 = 上限(超出即显式失败),0/负 = 不限。
// 老口径是硬编码 10 步 —— 真机反馈「长任务太容易撞线」(2026-09-22:连续几次
// 回合都死在「达到最大步数 10」,同一个回合换个问法就能跑完,说明是阈值不够而非死循环)。
// 不设上限仍不是死循环:用户随时可取消(TUI Esc / POST /api/control),工具各自带超时。
const maxStepsDefault = 0

// maxParallelToolCalls 同轮并行工具调用的并发上限(防模型一口气给几十个调用打爆资源)。
const maxParallelToolCalls = 4

// Plugin 实现 host-agent-loop。requires ctx.sessions/ctx.tools/ctx.llm/ctx.systemPrompt。
type Plugin struct{}

func (p *Plugin) Name() string { return "host-agent-loop" }

// Start 注入依赖并注册 ctx.agentLoop 服务。
func (p *Plugin) Start(c sdk.Ctx, m *sdk.Manifest) (sdk.Disposer, error) {
	var sessions sdk.SessionLog
	var tools sdk.ToolRegistry
	var llm sdk.LLMService
	var sp sdk.SystemPromptService
	if err := c.Inject("ctx.sessions", &sessions); err != nil {
		return nil, err
	}
	if err := c.Inject("ctx.tools", &tools); err != nil {
		return nil, err
	}
	if err := c.Inject("ctx.llm", &llm); err != nil {
		return nil, err
	}
	if err := c.Inject("ctx.systemPrompt", &sp); err != nil {
		return nil, err
	}
	// 提示通道(可选:未装配就跳过 —— 同 web/server.go 口径,不阻断自身启动)。
	// 溢出兜底压缩会改写模型看到的输入,属于“用户看不见的输入改写”,至少要在状态栏/toast 露面。
	var notices sdk.NoticeService
	_ = c.Inject("ctx.notices", &notices)
	loop := &Loop{c: c, sessions: sessions, tools: tools, llm: llm, sp: sp, notices: notices, tc: newTurnControl(), maxSteps: maxStepsFromManifest(m), locks: newKeyedMutex(), probe: &prefixProbe{}}
	// 多会话并行(实现 sdk.SessionRunner):会话目录按 id 给**独立**日志实例。
	// 两个可选服务都缺时只支持主会话 —— RunInSession 显式报错,不静默串行顶替。
	var sdir sdk.SessionDir
	_ = c.Inject("ctx.sessionDir", &sdir)
	loop.sdir = sdir
	var cs sdk.CwdSessions
	_ = c.Inject("ctx.cwdSessions", &cs)
	loop.cs = cs
	if err := c.Provide("ctx.agentLoop", loop); err != nil {
		return nil, err
	}
	// ctx.turnControl 回合控制(TUI Esc / Web /api/control 共用取消入口)。
	if err := c.Provide("ctx.turnControl", loop.tc); err != nil {
		return nil, err
	}
	// ctx.prefixProbe 前缀稳定性探针(只读诊断;查缓存命中率为什么低,见 prefixprobe.go)。
	if err := c.Provide("ctx.prefixProbe", sdk.PrefixProbe(loop.probe)); err != nil {
		return nil, err
	}
	return func() {}, nil
}

// control 实现 sdk.TurnControl:并发安全的回合取消注册表。
// 每次 Run 派生可取消 ctx 并 register 拿到 token,回合结束(任意路径)defer unregister。
// Cancel 先摘快照再解锁调用(回调可能触发 unregister,防自锁);CancelFunc 幂等。
// 同时实现 sdk.TurnSteerer:Steer 把消息投给运行中的回合(见 Steer)。
type control struct {
	mu      sync.Mutex
	seq     uint64
	cancels map[uint64]context.CancelFunc
	turns   map[uint64]*turn // 与 cancels 同键(tok):Steer 定向用
	// owner tok → 归一化会话 id(空 = 主会话):CancelSession 只打中目标会话的回合。
	owner map[uint64]string
}

func newTurnControl() *control {
	return &control{
		cancels: map[uint64]context.CancelFunc{},
		turns:   map[uint64]*turn{},
		owner:   map[uint64]string{},
	}
}

// register 注册一个回合(取消函数 + 回合状态),返回注销 token。
func (c *control) register(fn context.CancelFunc, t *turn) uint64 {
	return c.registerSession(fn, t, "")
}

// registerSession 同 register,但带上会话归属(按会话取消/列举的根据)。
//
// tok 取**锁内快照**再返回:此前是 `Unlock()` 之后 `return c.seq` —— 串行时看不出问题,
// 多会话并行(两个回合同时注册)时就是真 data race(`-race` 直接逮到)。
func (c *control) registerSession(fn context.CancelFunc, t *turn, session string) uint64 {
	c.mu.Lock()
	c.seq++
	tok := c.seq
	c.cancels[tok] = fn
	c.turns[tok] = t
	c.owner[tok] = session
	c.mu.Unlock()
	return tok
}

func (c *control) unregister(tok uint64) {
	c.mu.Lock()
	delete(c.cancels, tok)
	delete(c.turns, tok)
	delete(c.owner, tok)
	c.mu.Unlock()
}

// CancelSession 取消该会话正在跑的回合(归一化后比较;空 = 主会话),返回是否命中。
func (c *control) CancelSession(session string) bool {
	c.mu.Lock()
	fns := make([]context.CancelFunc, 0, 1)
	for tok, fn := range c.cancels {
		if c.owner[tok] == session {
			fns = append(fns, fn)
		}
	}
	c.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
	return len(fns) > 0
}

// runningSessions 当前有回合在跑的会话 id(每个只列一次;含主会话空串)。
func (c *control) runningSessions() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := map[string]bool{}
	out := make([]string, 0, len(c.cancels))
	for tok := range c.cancels {
		s := c.owner[tok]
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// Steer 实现 sdk.TurnSteerer:把 text 投给最近注册的运行中回合,返回是否投出。
// 为何取最近:同一时刻正常只有一个交互回合(TUI/Web 各自串行化提交,定时任务回合由
// host-schedule 的 waitIdle 保证不与人回合并发),取最近 = 取那个唯一回合。
// 投递本身不阻塞(消息进回合队列),实际注入与落账发生在下一次模型请求组装之前。
func (c *control) Steer(text string) (bool, error) {
	return c.steerTo("", false, text)
}

// SteerSession 实现 sdk.TurnSteererSession:只投给**指定会话**的运行中回合。
// 多会话并行时不能靠「最近注册」猜(闸门按会话判运行中,投递按全局最近,两把锁的键不同)。
// session 为归一化会话键(空 = 主会话),与 registerSession 的 owner 同口径。
func (c *control) SteerSession(session, text string) (bool, error) {
	return c.steerTo(session, true, text)
}

// steerTo 转向投递内核:bySession=false 时取最近注册的回合(旧语义/单会话),
// true 时只取 owner == session 的那一个。
func (c *control) steerTo(session string, bySession bool, text string) (bool, error) {
	if strings.TrimSpace(text) == "" {
		return false, errors.New("agentloop: 转向消息为空")
	}
	c.mu.Lock()
	var latest uint64
	var t *turn
	for tok, tt := range c.turns {
		if tt == nil {
			continue
		}
		if bySession && c.owner[tok] != session {
			continue
		}
		if t == nil || tok > latest {
			latest, t = tok, tt
		}
	}
	c.mu.Unlock()
	if t == nil {
		return false, nil // 无匹配回合:调用方回落(TUI 入队 / Web 409)
	}
	t.pushSteer(text)
	return true, nil
}

func (c *control) Running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.cancels) > 0
}

func (c *control) Cancel() {
	c.mu.Lock()
	fns := make([]context.CancelFunc, 0, len(c.cancels))
	for _, fn := range c.cancels {
		fns = append(fns, fn)
	}
	c.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// keyedMutex 按会话 id 一把锁的串行化器。
//
// 为什么从一把全局锁改成按会话(第一百零一批):`sessions` 的追加与 DeriveMessages 是
// **单写者**模型 —— 但单写者说的是「**一个** Log 的单写者」,不是「整个进程只能跑一个回合」。
// 逐会话实例化(经 ctx.sessionDir)之后,每个会话有自己的 Log,因此互不相干的两个会话
// 可以各跑各的回合 —— 而**同一会话内仍严格串行**(键为空 = 主会话)。
type keyedMutex struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func newKeyedMutex() *keyedMutex { return &keyedMutex{locks: map[string]*sync.Mutex{}} }

// Lock 取该会话的锁并加锁(同一 key 复用同一把)。**零值可用**(map 惰性建)。
func (k *keyedMutex) Lock(key string) func() {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[string]*sync.Mutex{}
	}
	m, ok := k.locks[key]
	if !ok {
		m = &sync.Mutex{}
		k.locks[key] = m
	}
	k.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// Loop 实现 sdk.AgentLoop。
type Loop struct {
	c        sdk.Ctx
	sessions sdk.SessionLog
	tools    sdk.ToolRegistry
	llm      sdk.LLMService
	sp       sdk.SystemPromptService
	notices  sdk.NoticeService // 可选(ctx.notices 未装配 = nil:跳过提示,不阻断)
	tc       *control          // ctx.turnControl 实现(回合取消注册表)
	maxSteps int               // 单轮最大步数(<=0 = 不限;见 maxStepsDefault)

	// locks 回合串行化:**按会话**一把锁(空键 = 主会话 = 原全局串行语义)。
	// 同一会话内两个回合交错会让工具结果错位,所以每个会话仍严格串行;
	// 不同会话各有自己的 Log,互不干涉,可以并行。
	locks *keyedMutex
	// sdir 会话目录(可选;缺 = 只支持主会话)。cs 当前打开的会话(用于把「当前会话」
	// 这个 UI 概念与 id 对齐,好让 sid="" 与 sid=当前 走同一条路径)。
	sdir sdk.SessionDir
	cs   sdk.CwdSessions
	// probe 前缀指纹探针(只读诊断;查缓存命中率为什么低)。零值可用(record 判 nil,
	// 接口方法判 nil),所以单元测试里不装配也能跑。
	probe *prefixProbe
}

// turn 单回合状态(每回合独立对象;修复:此前挂在 Loop 上被并发回合互相踩)。
type turn struct {
	finished        bool   // 本轮是否应结束
	reminded        bool   // 本回合已给过伪调用提醒(每回合最多 1 次,防无限修正循环)
	reminder        string // 待注入下轮的提醒消息(伪调用检测触发)
	overflowRetried bool   // 本回合已因“端点报超窗”强制压缩并重试过(硬上限 1 次,防形成重试环)

	// steers 本回合中用户插进来的消息(人在模型跑工具链时按 Enter)。
	// 投递点 = 下一次模型请求组装之前(step 开头 drain)→ 模型在**本回合内**看到并响应,
	// 而不是等本回合结束另起一回合(口径:Enter 加入当前会话)。
	// 加锁:Steer 来自事件回调/其它 goroutine,drain 在回合 goroutine。
	steerMu sync.Mutex
	steers  []string
}

// pushSteer 暂存一条转向消息(等下一次 step 边界注入)。
func (t *turn) pushSteer(text string) {
	t.steerMu.Lock()
	t.steers = append(t.steers, text)
	t.steerMu.Unlock()
}

// takeSteers 取走全部待注入转向消息(原序;无则 nil)。
func (t *turn) takeSteers() []string {
	t.steerMu.Lock()
	defer t.steerMu.Unlock()
	if len(t.steers) == 0 {
		return nil
	}
	out := t.steers
	t.steers = nil
	return out
}

// hasSteers 是否还有未注入的转向消息(回合收尾判据:有则本回合不结束)。
func (t *turn) hasSteers() bool {
	t.steerMu.Lock()
	defer t.steerMu.Unlock()
	return len(t.steers) > 0
}

// appendEvents 记录会话事件并返回首个错误。
// sess 显式下传:回合知道自己属于哪个会话,不能靠 Loop 上的字段(那在并行下是共享的)。
// 记录失败必须显式失败(此前全部忽略返回值 → 日志满/写盘失败时静默丢历史而模型仍继续)。
func (l *Loop) appendEvents(sess sdk.SessionLog, evs ...sdk.SessionEvent) error {
	for _, ev := range evs {
		if err := sess.Append(ev); err != nil {
			return err
		}
	}
	return nil
}

// injectSteers 把待注入的转向消息逐条落账为 EventUserMessage(原序、逐条独立帧:
// 导出/轨迹视图的分隔与用户实际发送一致,不合并成一段文本)。
// 必须在 assemble 之前调用:assemble 经 DeriveMessages 读日志,只推内存队列模型看不到
// (不变量:模型可见即已记录)。
func (l *Loop) injectSteers(sess sdk.SessionLog, t *turn) error {
	msgs := t.takeSteers()
	for _, m := range msgs {
		if err := l.appendEvents(sess, sdk.SessionEvent{Kind: sdk.EventUserMessage,
			Payload: sdk.UserMessage{Content: m}}); err != nil {
			return fmt.Errorf("session log: %w", err)
		}
	}
	return nil
}

// emitProgress 发一条工具进度(C1):走**该会话的事件通道**,但不落盘
// (过程不是事实 —— 落盘会灌满会话文件、重放再吐一遍、白占 token 预算)。
//
// 通道选择:会话事件名(sdk.SessionEventName(sess 会话 id))⇒ 界面按会话归位天然正确,
// 消费方不必各自实现归属过滤;「广播不落盘」由会话日志实现 sdk.SessionBroadcaster
// 的 BroadcastTransient 提供(见 plugins/host/host-session-log)。
//
// 失败即静默:进度是**锦上添花**,发不出去不该影响工具执行(工具已经在跑,
// 用户还要拿结果)。
//
// seq 由调用方给(每次调用内递增):并行工具调用各有各的序号空间,
// 用全局计数器会让两个调用的序号交错,UI 侧无法按序号丢弃乱序块。
func (l *Loop) emitProgress(sess sdk.SessionLog, ctx context.Context, seq int, tool, chunk string) {
	if chunk == "" {
		return
	}
	b, ok := sess.(sdk.SessionBroadcaster)
	if !ok {
		return // 该会话日志不支持瞬时广播 ⇒ 本次没有进度(工具照常执行)
	}
	ev := sdk.SessionEvent{
		Kind: sdk.EventToolProgress,
		Payload: sdk.ToolProgressEvent{
			CallID: sdk.ToolCallIDFrom(ctx),
			Name:   tool,
			Chunk:  chunk,
			Seq:    seq,
			// Session 归属:多会话并行时,界面据此把进度落到**对的那一页**。
			// 与 usage 事件同口径(见 sdk.UsageEvent.Session)。
			// 注:通道本身已按会话分流,此字段是冗余的**说明性**信息。
			Session: sdk.SessionFromContext(ctx),
		},
	}
	// 发不出去不是错误(可能没订阅者/总线已关);不打断工具。
	_ = b.BroadcastTransient(ev)
}

// emitDroppedSteers 回合结束(任意路径:完成/取消/失败)时把仍未注入的转向消息经事件
// 交回发起端(TUI 回「待发」队列 / Web 推回输入框)。
// 已注入的已落账(属于历史)不在此列 —— 语义是「你的话没被模型看到,还给你」,
// 不是「撤回你说过的话」。不静默丢:事件名 agent/steer-dropped,载荷 []string。
func (l *Loop) emitDroppedSteers(t *turn) {
	left := t.takeSteers()
	if len(left) == 0 {
		return
	}
	l.c.Emit(context.Background(), "agent/steer-dropped", left, sdk.Emit)
}

// Run 处理一次用户输入直至一轮完成(无附件;等价 RunWithAttachments nil)。
func (l *Loop) Run(ctx context.Context, input string) error {
	return l.RunWithAttachments(ctx, input, nil)
}

// RunWithAttachments 处理一次用户输入(附件一期:图片随消息视觉注入,文件路径引用)。
func (l *Loop) RunWithAttachments(ctx context.Context, input string, atts []sdk.Attachment) error {
	return l.run(ctx, "", input, atts)
}

// RunInSession 实现 sdk.SessionRunner:在指定会话执行一轮(sid 空 = 当前主会话)。
func (l *Loop) RunInSession(ctx context.Context, sid, input string) error {
	return l.run(ctx, sid, input, nil)
}

// run 回合主体:先解析会话拿到**这一回合专属**的日志,再取该会话的串行锁,
// 之后 sess 一路下传(追加事件 / step / 压缩都只在它上面写)。
func (l *Loop) run(ctx context.Context, sid, input string, atts []sdk.Attachment) error {
	sess, release, err := l.acquire(sid)
	if err != nil {
		return err
	}
	defer release()
	// 回合串行化(按会话;同会话交错会让工具结果错位,不静默交错)。
	// 键取归一化后的 sid(空 = 主会话),与注册给 turnControl 的键保持一致。
	lockKey := l.resolveKey(sid)
	unlock := l.locks.Lock(lockKey)
	defer unlock()

	// 回合级可取消 ctx:派生 child 并注册到 ctx.turnControl(TUI Esc/Web 取消经
	// Cancel() 取消同一回合);父 ctx 取消沿链生效;回合结束(任意返回路径)注销并释放。
	//
	// 同时注入**会话归属**(sdk.WithSessionContext):下游的审批/提问弹层据此知道
	// 「这个待办属于哪个会话」—— 多会话并行时,前端才不会把 A 会话的审批弹到 B 会话上
	// (甚至让用户在 B 上误按、替 A 做决定)。
	runCtx, runCancel := context.WithCancel(ctx)
	runCtx = sdk.WithSessionContext(runCtx, l.sessionIDOf(sid))
	defer runCancel()
	t := &turn{} // 回合级状态(伪调用提醒每回合至多一次;转向注入见 turn.steers)
	// 回吐:取消/失败时仍未注入的转向消息不得静默丢(见 emitDroppedSteers)
	defer l.emitDroppedSteers(t)
	var tok uint64
	if l.tc != nil { // 直接构造的 Loop(旧测试/无 turnControl 场景)跳过注册
		tok = l.tc.registerSession(runCancel, t, lockKey)
		defer l.tc.unregister(tok)
	}

	l.c.Emit(runCtx, "agent/status", "running", sdk.Emit)
	// turn/start:回合起点标记(与 turn/end 配对;此前只声明未发出,S-P0-1 轨迹视图需要
	// 权威回合边界)。nil 载荷不参与 DeriveMessages 投影,旧会话缺该帧也能正常工作。
	if err := l.appendEvents(sess,
		sdk.SessionEvent{Kind: sdk.EventTurnStart},
		sdk.SessionEvent{Kind: sdk.EventUserMessage, Payload: sdk.UserMessage{Content: input, Attachments: atts}},
	); err != nil {
		l.c.Emit(context.Background(), "agent/status", "idle", sdk.Emit)
		return fmt.Errorf("session log: %w", err)
	}
	for step := 0; l.maxSteps <= 0 || step < l.maxSteps; step++ {
		if err := l.step(runCtx, t, sess); err != nil {
			if errors.Is(err, context.Canceled) {
				_ = l.appendEvents(sess, sdk.SessionEvent{Kind: sdk.EventTurnEnd, Payload: "cancelled"})
			} else {
				l.c.Emit(runCtx, "agent/error", err, sdk.Emit)
			}
			l.c.Emit(context.Background(), "agent/status", "idle", sdk.Emit)
			return err
		}
		if t.finished {
			break
		}
	}
	if !t.finished {
		// 步数耗尽(仅在配了 data.max_steps > 0 时可达):此前静默记为 "done" 并返回 nil ——
		// 模型/用户都看不出"未收敛"。现显式失败,但事实不再被掩盖。
		err := fmt.Errorf("agent: 达到最大步数 %d 仍未完成(可能工具循环或模型未收敛;data.max_steps 放宽或设 0 取消上限)", l.maxSteps)
		_ = l.appendEvents(sess, sdk.SessionEvent{Kind: sdk.EventTurnEnd, Payload: "max_steps"})
		l.c.Emit(context.Background(), "agent/error", err, sdk.Emit)
		l.c.Emit(context.Background(), "agent/status", "idle", sdk.Emit)
		return err
	}
	if err := l.appendEvents(sess, sdk.SessionEvent{Kind: sdk.EventTurnEnd, Payload: "done"}); err != nil {
		l.c.Emit(context.Background(), "agent/status", "idle", sdk.Emit)
		return fmt.Errorf("session log: %w", err)
	}
	// 自动生成记忆:回合正常结束后投一次(非阻塞;失败不影响回合终态)。
	l.observeTurn(sess, sid, input)
	l.c.Emit(context.Background(), "agent/status", "idle", sdk.Emit)
	return nil
}

// step 执行一轮 ReAct 迭代(单次模型请求 + 其工具调用)。
func (l *Loop) step(ctx context.Context, t *turn, sess sdk.SessionLog) error {
	t.finished = false
	// 回合已被取消:不再开新步骤(否则会消费掉待注入的插话,并写一个没有 step/end 的
	// step/start)。待注入消息留给 emitDroppedSteers 交回发起端。
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := l.appendEvents(sess, sdk.SessionEvent{Kind: sdk.EventStepStart}); err != nil {
		return fmt.Errorf("session log: %w", err)
	}

	// agent/pre-step:waterfall 扩展点(M2 无监听器则直过;改写/拒绝留 policy 阶段)
	if _, err := l.c.Emit(ctx, "agent/pre-step", nil, sdk.Waterfall); err != nil {
		return fmt.Errorf("pre-step rejected: %w", err)
	}

	// 转向注入:上一步的工具结果已落账,下一次模型请求组装之前把用户中途插进来的
	// 消息补成 EventUserMessage(见 injectSteers;必须在 assemble 之前)。
	if err := l.injectSteers(sess, t); err != nil {
		return err
	}

	// assemble 组装本轮请求(历史投影 + 工具 schema + 伪调用提醒)。
	// 抽成函数供溢出兜底路径重新组装:强制压缩会改写投影,重试必须用压缩后的历史;
	// 提醒只注入一次(首次组装已消费 t.reminder),重试不得重复追加。
	assemble := func() *sdk.LLMRequest {
		// 必须用**本回合的日志**(sess),不是 l.sessions(主单例)。
		//
		// 这一行原先写的是 l.sessions.DeriveMessages() —— 第一百零一批把 sess 一路下传,
		// 唯独漏了这里。后果不是"少一段历史",而是**跨会话串上下文**:非当前会话跑回合时,
		// 模型看到的是**主会话**的对话,而它自己这轮的输入/工具结果全都不在上下文里。
		// 单会话下看不出来(那时 sess 就是主单例),多会话并行(页签)下一轮就露馅:
		// 各会话的请求内容会一模一样(实测 4 个会话的模型请求全部拿到同一个任务文本)。
		history := sess.DeriveMessages()
		// 工具列表按**本回合所属会话**过滤(角色收窄的工具不该出现在别的页签里);
		// 拿不到按会话的实现时回落无参 List(单会话/外部实现,行为逐字不变)。
		tools := l.tools.List()
		if cc, ok := l.tools.(sdk.ContextualToolCatalogue); ok {
			tools = cc.ListFor(ctx)
		}
		// 当前查询(供片段按话题现算,如跨会话记忆的 top-K 检索):唯一来源是本回合日志里
		// **最后一条用户消息** —— steer 已由 injectSteers 落账,所以中途插话也在这里可见。
		// 没实现 ContentFor 的片段忽略这个值,行为逐字不变。
		recallCtx := sdk.WithQuery(ctx, recallQuery(history))
		messages := l.sp.Assemble(history, tools)
		if cp, ok := l.sp.(sdk.ContextualSystemPrompt); ok {
			messages = cp.AssembleFor(recallCtx, history, tools)
		}
		// 尾部附加(如按当前话题检索到的跨会话记忆):只能追加在**末尾** ——
		// 放进系统提示就是前缀改写,提示缓存从那一点起全部按全价计(见 sdk.MessageAugmenter)。
		// 运行期懒解析:host-memory 在 bundle 里排在 host-agent-loop 之后,Start 期拿不到。
		//
		// historyLen 是**真实会话历史**的长度:附加块不落账(只本次请求可见),下一步就不在
		// messages 里了 —— 如果让它参与前缀指纹,每次都会报"前缀被改写",而实际损失只是
		// 上一步末尾那一小段。所以下面的探针只对 [:historyLen] 取样。
		historyLen := len(messages)
		var aug sdk.MessageAugmenter
		if err := l.c.Inject("ctx.messageAugment", &aug); err == nil && aug != nil {
			messages = aug.Augment(recallCtx, messages)
		}
		// 伪调用提醒注入(上步检测到文本伪造工具调用;作为追加输入给模型修正机会)
		if t.reminder != "" {
			messages = append(messages, sdk.LLMMessage{Role: sdk.RoleUser, Content: t.reminder})
			t.reminder = ""
		}
		// 前缀指纹取样(只读诊断;开销见 prefixprobe.go 头注)。
		// 只取真实历史,不含尾部附加的临时块(见上面对 historyLen 的注释)。
		l.probe.record(messages[:historyLen], tools)
		return &sdk.LLMRequest{Messages: messages, Tools: tools}
	}

	var (
		content strings.Builder
		calls   []sdk.ToolCall
		final   sdk.LLMResponse
	)
	onChunk := func(ev sdk.LLMStreamEvent) error {
		if ev.Delta != "" {
			content.WriteString(ev.Delta)
		}
		// 思维增量也必须落流(仅正文落流会让推理模型的 thinking 增量整段丢失 →
		// TUI 思维块 / 导出 HTML 思考块 / ACP thinking 永远为空,只剩键位可验)。
		if ev.Delta != "" || ev.Thinking != "" {
			if err := l.appendEvents(sess, sdk.SessionEvent{Kind: sdk.EventAssistantChunk, Payload: ev}); err != nil {
				return fmt.Errorf("session log: %w", err)
			}
		}
		if ev.ToolCallID != "" {
			idx := findCall(&calls, ev.ToolCallID)
			calls[idx].Name += ev.ToolCallName
			calls[idx].Arguments += ev.ToolCallArgs
		}
		if ev.Done {
			final = sdk.LLMResponse{Message: ev.Message, FinishReason: ev.FinishReason, Usage: ev.Usage}
		}
		return nil
	}

	// 结构化 tool_calls 依赖 tools 下发(此前只注入系统提示文本,模型无法走 API 结构化调用,只能正文伪调用 → 工具永不执行)
	req := assemble()
	resp, err := l.llm.Complete(ctx, req, onChunk)
	// 溢出兜底:端点报超窗时**压缩后重试同一回合**,最多 maxOverflowAttempts 轮。
	//
	// 为何必需:阈值再准也有估偏来源(非均匀 token 分布/CJK/图片/长单轮几十个工具结果/
	// cpt 未收敛),一旦端点真的拒了,不重试就只能让用户自己 /compact 再重问。
	//
	// 为何是**多轮**而不是 1 次(2026-10-07 用户真机):折叠有硬约束 —— 水位不得越过
	// 最后一个用户轮(host-session-log)。当超窗量大于「最后一轮之前可折叠的部分」时,一轮
	// 压不下来,而剩下的差额往往再折一轮就够了。实测卡住的那次是 512K 窗口、请求 697K
	// (超 36%),单轮折叠后仍超,直接把用户挡在门外 —— 提示语让他自己 /compact,等于把
	// 我们本该自动做的一步推给了用户。
	//
	// 为何要有上限:每轮都是一次真实请求(理论上计费),无界重试既慢又可能重复计费。
	// 三轮是「够用且可解释」的折中;超窗请求通常不计费,但不拿这个当保证。
	overflowHint := ""
	if err != nil && !t.overflowRetried && sdk.IsContextOverflowError(err) {
		t.overflowRetried = true
		for attempt := 1; attempt <= maxOverflowAttempts; attempt++ {
			content.Reset() // 失败尝试已落流的部分增量不得混进重试结果
			calls = nil
			final = sdk.LLMResponse{}
			folded, ferr := l.compressOnOverflow(sess)
			if ferr != nil {
				overflowHint = "自动压缩不可用(" + ferr.Error() + ")"
				break
			}
			if attempt == 1 {
				l.publishOverflowNotice(folded) // 只在第一次通知:重复提示反而像故障
			}
			req = assemble() // 折叠立即生效:重试发出去的是压缩后的历史
			resp, err = l.llm.Complete(ctx, req, onChunk)
			if err == nil || !sdk.IsContextOverflowError(err) {
				break // 好了,或换了个别的错(那不是压缩能解决的,原样报出去)
			}
			if attempt == maxOverflowAttempts {
				overflowHint = fmt.Sprintf("已自动压缩 %d 次仍超窗", attempt)
			}
		}
	}
	if err != nil {
		if overflowHint != "" && !errors.Is(err, context.Canceled) {
			// 如实告知已经试过什么,并给两条人话出路(不静默把失败原样丢给用户)。
			err = fmt.Errorf("%w(%s:可先 /compact,或换用窗口更大的模型)", err, overflowHint)
		}
		// 包装模型名(host-usage-stats 经 agent/error 解析错误文本学习窗口;
		// Unwrap 保留,重试/取消 errors.Is 判定不变)
		return &sdk.LLMError{Model: req.Model, Err: err}
	}
	if resp != nil {
		final = *resp
	}
	if len(calls) > 0 {
		final.Message.ToolCalls = calls
	} else if len(final.Message.ToolCalls) > 0 {
		// 适配器内部累积的 tool_calls(如 anthropic:它按 content block 累积,不发增量
		// ToolCallID 事件)。此前只认增量累积 → anthropic 侧的工具调用**永不执行**:
		// 回合被当成"无工具调用"直接结束(正文照出,工具静默不跑)。
		calls = final.Message.ToolCalls
	}
	if final.Message.Content == "" {
		final.Message.Content = content.String()
	}

	// 持久记录 assistant/message(模型可见即已记录)
	if err := l.appendEvents(sess, sdk.SessionEvent{Kind: sdk.EventAssistantMessage,
		Payload: sdk.AssistantMessage{Content: final.Message.Content, ToolCalls: final.Message.ToolCalls}}); err != nil {
		return fmt.Errorf("session log: %w", err)
	}

	// 记录本轮 token 消耗(session/usage;无 usage 数据不记)。
	// 携带请求模型名(host-llm 已在 req.Model 填当前模型,统计按模型解析上下文窗口)
	// 与**会话归属**(Session:多会话并行时统计要按会话分桶 —— 原先是一个全局累加器,
	// 页签之间会互相清零)。
	if final.Usage.PromptTokens > 0 || final.Usage.CompletionTokens > 0 {
		ue := sdk.UsageEvent{Model: req.Model, Usage: final.Usage, Session: sdk.SessionFromContext(ctx)}
		if err := l.appendEvents(sess, sdk.SessionEvent{Kind: sdk.EventUsage, Payload: ue}); err != nil {
			return fmt.Errorf("session log: %w", err)
		}
		// 额外发一条**实例级**事件:统计服务只订阅主会话的事件名,而会话事件名是 per-session
		// 命名空间(session/event/<id>),它没法"订阅全部会话" —— 非主会话的用量压根收不到。
		// 这条只是通知通道(账本仍以会话日志为准),与 EventUsageWindow 同款。
		if l.c != nil {
			_, _ = l.c.Emit(context.Background(), sdk.EventUsageRecorded, ue, sdk.Emit)
		}
	}

	if len(calls) == 0 {
		// 无真实工具调用但正文含伪调用标记(如 <tool_calls>/<invoke>):给一次提醒修正机会
		if !t.reminded && containsFakeToolCall(final.Message.Content) {
			t.reminded = true
			t.reminder = fakeToolCallReminder()
			if err := l.appendEvents(sess, sdk.SessionEvent{Kind: sdk.EventStepEnd}); err != nil {
				return fmt.Errorf("session log: %w", err)
			}
			return nil // 不结束:下一轮带提醒重新请求
		}
		// 用户在本回合中插了话(尚未注入)→ 不收尾:下一 step 开头注入后继续本回合。
		if t.hasSteers() {
			if err := l.appendEvents(sess, sdk.SessionEvent{Kind: sdk.EventStepEnd}); err != nil {
				return fmt.Errorf("session log: %w", err)
			}
			return nil // 不结束:下一轮带转向消息继续
		}
		t.finished = true
		if err := l.appendEvents(sess, sdk.SessionEvent{Kind: sdk.EventStepEnd}); err != nil {
			return fmt.Errorf("session log: %w", err)
		}
		return nil
	}

	// 执行工具调用(结果经 tool/result 事件与流水线;日志派生 RoleTool 消息供下轮)。
	// 一轮可含多个调用(OpenAI/Anthropic 均支持并行 tool_calls):**并发执行** —— 串行会互等阻塞,
	// 典型是 ask_user_question 这类等用户作答的工具(第一问阻塞时第二问永远到不了,
	// 问题栈/「待答 N」无法成立)。事件落序固定为调用序(先全部 tool/call,再按序 tool/result),
	// 会话日志重放语义与串行时完全一致;单调用仍走原同步路径,行为零变化。
	for _, call := range calls {
		if err := l.appendEvents(sess, sdk.SessionEvent{Kind: sdk.EventToolCall,
			Payload: sdk.ToolCallEvent(call)}); err != nil {
			return fmt.Errorf("session log: %w", err)
		}
	}
	type toolOutcome struct{ content, errText, data, offloadID string }
	outcomes := make([]toolOutcome, len(calls))
	runOne := func(i int) {
		defer func() { // 并行分支:单工具 panic 不得带走整个进程(转为结构化错误回传模型)
			if r := recover(); r != nil {
				outcomes[i] = toolOutcome{errText: fmt.Sprintf("工具 %q panic: %v", calls[i].Name, r)}
			}
		}()
		// 进度通道(C1):把**模型侧 call id** 与一个进度 sink 挂进 ctx ——
		// sink 把工具的增量输出转成 tool/progress 事件(只走 UI 通道,不进会话日志)。
		// 没有它,一个跑 3 分钟的构建在界面上只有一个转圈:看不出在动、在等什么、
		// 是不是卡住了,"取消"也像失灵。
		tctx := sdk.WithToolCallID(ctx, calls[i].ID)
		var seq atomic.Int64 // 本次调用的进度序号(同一调用内递增)
		th := &progressThrottle{}
		th.emit = func(text string) {
			l.emitProgress(sess, tctx, int(seq.Add(1)), th.tool, text)
		}
		tctx = sdk.WithToolProgressReporter(tctx, func(tool, chunk string) error {
			th.add(tool, chunk)
			return nil
		})
		res, err := l.tools.Execute(tctx, calls[i].Name, calls[i].Arguments)
		th.flush() // 工具结束:把窗口内剩下的增量一次性发出(不许丢文本)
		switch {
		case err != nil:
			outcomes[i] = toolOutcome{errText: err.Error()}
		case res != nil:
			outcomes[i] = toolOutcome{content: res.Content, errText: res.Error, data: res.Data, offloadID: res.OffloadID}
		}
	}
	switch {
	case len(calls) == 1:
		runOne(0)
	case len(calls) > 1:
		sem := make(chan struct{}, maxParallelToolCalls)
		var wg sync.WaitGroup
		for i := range calls {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				runOne(i)
			}(i)
		}
		wg.Wait()
	}
	for i, call := range calls {
		if outcomes[i].content == "" && outcomes[i].errText == "" {
			continue // 与串行路径一致:结果为 nil 且无错时不落事件
		}
		// 一行人话摘要(宿主算,两端同源):内容是 JSON,直接截断显示等于给用户看开销
		// 而不是结论(见 internal/toolsummary 的头注)。
		//
		// 摘要必须按**原文**算(2026-10-23 工具结果分流):分流后 Content 是瘦身版,
		// 拿它很难得出真结论 —— `shell` 跑十万行日志被裁到 4 行,摘要会说"输出 4 行",
		// 那是假数。Data 非空 = 它是原文。
		sumSrc := outcomes[i].content
		if outcomes[i].data != "" {
			sumSrc = outcomes[i].data
		}
		sum := toolsummary.Summarize(call.Name, sumSrc, outcomes[i].errText)
		if aerr := l.appendEvents(sess, sdk.SessionEvent{Kind: sdk.EventToolResult,
			Payload: sdk.ToolResultEvent{CallID: call.ID, Name: call.Name, Content: outcomes[i].content,
				Error: outcomes[i].errText, Data: outcomes[i].data, Summary: sum.Text, SummaryErr: sum.Err,
				OffloadID: outcomes[i].offloadID}}); aerr != nil {
			return fmt.Errorf("session log: %w", aerr)
		}
	}
	if err := l.appendEvents(sess, sdk.SessionEvent{Kind: sdk.EventStepEnd}); err != nil {
		return fmt.Errorf("session log: %w", err)
	}
	return nil
}

// fakeToolCallMarkers 文本伪调用强信号标记(小写比对)。模型把工具调用格式写进回复正文
// (未走结构化 tool_calls)时 gah 不会执行——检测这些标记以提醒模型,不静默"假装已调用"。
var fakeToolCallMarkers = []string{
	"<tool_calls>",
	"<tool_call>",
	"<invoke",
	"<function_call>",
	"<function_calls>",
	"<antml:invoke", // Claude XML 工具调用(正文形式=未执行)
	"<dsml>",
	"<mcptool",
}

// containsFakeToolCall 是否含正文伪调用标记(纯函数,可测)。空文本/无标记 → false。
func containsFakeToolCall(text string) bool {
	lower := strings.ToLower(text)
	for _, m := range fakeToolCallMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

// fakeToolCallReminder 伪调用提醒文案(注入模型;指出正文调用不会被执行、如何修正)。
func fakeToolCallReminder() string {
	return "【系统提醒】你的上一条回复包含文本形式的工具调用标记(如 <tool_calls>/<invoke>/<antml:invoke> 等),但 gah 不会执行正文中的调用——它只执行 API 结构化 tool_calls 字段里的工具调用。" +
		"若确实需要调用工具,请改用工具调用功能重新发起;若当前没有可用工具或调用未实际执行,请直接给出结论或如实说明,不要编造调用与结果。"
}

// compressOnOverflow 走 sdk.OverflowCompactor(host-session-log 实现):强制压缩一次。
// 未实现(旧装配/纯内存日志)⇒ 如实返回错误,让调用方把原因写进失败文案 ——
// 不能静默假装压过(那会让用户以为“已经帮我压了”而实际什么都没做)。
func (l *Loop) compressOnOverflow(sess sdk.SessionLog) (int, error) {
	oc, ok := sess.(sdk.OverflowCompactor)
	if !ok {
		return 0, errors.New("会话日志未提供溢出压缩能力")
	}
	return oc.CompressForOverflow()
}

// publishOverflowNotice 把“已自动压缩后重试”写进提示通道(ctx.notices 未装配则跳过)。
// 级别 info:自动恢复的好消息,不该打断人(桌面壳只对 warn/error 弹通知)。
func (l *Loop) publishOverflowNotice(folded int) {
	if l.notices == nil {
		return
	}
	body := "模型端点报上下文超窗,已压缩历史后重试本回合"
	if folded > 0 {
		body += fmt.Sprintf("(折叠 %d 帧为摘要)", folded)
	}
	l.notices.Publish(sdk.Notice{Level: sdk.NoticeInfo, Source: "host-agent-loop", Title: "已自动压缩上下文", Body: body})
}

// findCall 按 ToolCallID 定位或追加(流式增量聚合)。
func findCall(calls *[]sdk.ToolCall, id string) int {
	for i := range *calls {
		if (*calls)[i].ID == id {
			return i
		}
	}
	*calls = append(*calls, sdk.ToolCall{ID: id})
	return len(*calls) - 1
}

// maxStepsFromManifest 读插件 data.max_steps(缺省 maxStepsDefault = 不限)。
// 只认 yaml 解析出的 int;写错类型(如字符串)按缺省处理并留日志级别的事实即可 ——
// 这里不静默降级为"某个神秘上限":数据不对就等于没配。
func maxStepsFromManifest(m *sdk.Manifest) int {
	if m == nil {
		return maxStepsDefault
	}
	switch v := m.Data["max_steps"].(type) {
	case int:
		return v
	case float64:
		return int(v)
	}
	return maxStepsDefault
}

// —— 多会话并行(实现 sdk.SessionRunner)——
//
// resolveKey 把「当前打开的会话」归一成空键:主会话与「显式传入当前会话 id」必须落到
// 同一把锁、同一份日志,否则会出现「两个回合写同一个文件」(注册表实例 + 单例)。
func (l *Loop) resolveKey(sid string) string {
	sid = strings.TrimSpace(sid)
	if sid == "" || (l.cs != nil && sid == l.cs.CurrentSession()) {
		return ""
	}
	return sid
}

// sessionIDOf 该回合的**对外**会话 id(空 sid 或归一到当前会话 ⇒ 当前打开的会话 id)。
//
// 为什么与 resolveKey 分开:锁与日志按归一键(空 = 主会话)已经够了;而弹层归属、页签角标、
// 前端路由这些要拿**会话列表里的 id** 才对得上 —— 直接吐归一键 "" 的话前端无处可对应
// (与 running_sessions 已踩过的坑同源)。
func (l *Loop) sessionIDOf(sid string) string {
	if k := l.resolveKey(sid); k != "" {
		return k
	}
	if l.cs != nil {
		return l.cs.CurrentSession()
	}
	return ""
}

// acquire 取该会话的日志与归还函数。
//   - sid 空 / 归一后为空 ⇒ 主单例(ctx.sessions),不归还。
//   - 其余 ⇒ 经 ctx.sessionDir 取独立实例(同 id 复用同一实例),回合结束归还。
//   - 拿不到目录(sdir 未装配)或会话不存在 ⇒ 显式报错,不静默回落成"写进主会话"。
func (l *Loop) acquire(sid string) (sdk.SessionLog, func(), error) {
	key := l.resolveKey(sid)
	var lg sdk.SessionLog
	var release func()
	if key == "" {
		lg, release = l.sessions, func() {}
	} else {
		if l.sdir == nil {
			return nil, nil, fmt.Errorf("agent: 会话目录未装配(缺 ctx.sessionDir),无法在会话 %s 上执行回合", key)
		}
		v, err := l.sdir.Acquire(key)
		if err != nil {
			return nil, nil, fmt.Errorf("agent: 取会话 %s 的日志失败: %w", key, err)
		}
		lg, release = v, func() { l.sdir.Release(key) }
	}
	// 标记「有回合在写这份日志」:host-cwd-sessions 切换/删除当前会话前据此拒绝
	// (当前会话 = ctx.sessions 单例,切走时会对同一对象 Load 新路径 ⇒ 在跑的回合
	// 会把后半截写进新会话的文件)。置位/清零与 acquire/release 严格成对。
	bm, markable := lg.(sdk.BusyMarker)
	if markable {
		bm.MarkBusy()
	}
	return lg, func() {
		if markable {
			bm.MarkIdle()
		}
		release()
	}, nil
}

// CancelSession 实现 sdk.SessionRunner:只取消该会话的回合(其他会话不受影响)。
func (l *Loop) CancelSession(sid string) bool {
	if l.tc == nil {
		return false
	}
	return l.tc.CancelSession(l.resolveKey(sid))
}

// RunningSessions 实现 sdk.SessionRunner:正在跑的会话 id(空串 = 主会话)。
func (l *Loop) RunningSessions() []string {
	if l.tc == nil {
		return nil
	}
	return l.tc.runningSessions()
}

var _ sdk.SessionRunner = (*Loop)(nil)

// maxOverflowAttempts 溢出兜底的「压缩→重试」最多轮数。
//
// 取 3 的理由:折叠受「水位不得越过最后一个用户轮」约束,单轮常常不够(见调用处注释);
// 而每轮都是一次真实请求,无界重试既慢又可能重复计费。
const maxOverflowAttempts = 3
