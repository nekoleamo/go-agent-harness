// Package hostbridge 提供 host-bridge 插件:外部进程插件桥(宿主侧,崩溃隔离)。
// 扫描外部插件目录,加载 tool-* 二进制(自建 stdio + net/rpc 传输,见 transport.go),注册为 sdk.Tool;
// P0:工具级超时(TimeOutMs 覆写全局 3s)+ 进程崩溃自动拉起(连接错误
// → 节流重建进程,下次调用走新实例);多工具协议(ExecuteNamed/Definitions,
// 旧单工具协议自动回退);执行可中断(CallID + Plugin.Cancel,回合适时取消)。
package hostbridge

import (
	"context"
	"fmt"
	"log/slog"
	"net/rpc"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nekoleamo/go-agent-harness/internal/watch"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// Plugin 实现 host-bridge。requires ctx.tools;data.dir 指定外部插件目录。
type Plugin struct{}

func (p *Plugin) Name() string { return "host-bridge" }

// Start 扫描目录并注册外部工具。
func (p *Plugin) Start(c sdk.Ctx, m *sdk.Manifest) (sdk.Disposer, error) {
	var dir string
	if m != nil && m.Data != nil {
		if d, ok := m.Data["dir"].(string); ok && d != "" {
			dir = d
		}
	}
	if dir == "" {
		dir = filepath.Join(pluginHome(), "plugins") // P1:默认 home/plugins(方案B 释放目录)
	}
	var tools sdk.ToolRegistry
	if err := c.Inject("ctx.tools", &tools); err != nil {
		return nil, err
	}
	// M14 外部命令桥:可选注入 ctx.commands(未装配/无 TUI 场景 = 外部命令不注册,
	// 工具不受影响;对齐 host-jobs 可选注入模式)
	var cmds sdk.CommandRegistry
	_ = c.Inject("ctx.commands", &cmds)
	// 宿主回调通道(M6.8 外部化):外部进程经 GAH_CB_ADDR 请求宿主服务
	// (tools/jobs/fanout;jobs/fanout 未装配时对应回调返回显式错误)
	var jobs sdk.JobService
	var fanout sdk.FanoutService
	_ = c.Inject("ctx.jobs", &jobs)
	_ = c.Inject("ctx.fanout", &fanout)
	cbToken := randomToken() // M7 鉴权:本进程随机 token,经 GAH_CB_TOKEN 注入外部进程
	cb := NewCallback(tools, jobs, fanout, cbToken)
	// S-P1-1 外部化补齐:外部进程的文件工具没有宿主 Ctx,写盘审计经 change.record 回传。
	// 未装配 ctx.sessions(极简 profile)时保持 nil → 回调显式报错(不静默丢审计)。
	var sess sdk.SessionLog
	_ = c.Inject("ctx.sessions", &sess)
	if sess != nil {
		cb.SetChangeSink(func(ev sdk.FileChangeEvent) error {
			// Rel 外部进程取不到(它没有沙箱根),宿主按自己的工作区根补算。
			// 沙箱**现取**:policy-guard 可能晚于本插件启动(装配顺序无保证)。
			if ev.Rel == "" {
				var sbx sdk.Sandbox
				if c.Inject("ctx.sandbox", &sbx) == nil {
					ev.Rel = relToRoot(sbx, ev.Path)
				}
			}
			return sess.Append(sdk.SessionEvent{Kind: sdk.EventFileChange, Payload: ev})
		})
	}
	cbAddr, cbClose, err := serveCallback(cb)
	if err != nil {
		return nil, err
	}
	b := &Bridge{dir: dir, tools: tools, cmds: cmds, hostCtx: c, entries: map[string]*extEntry{}, cbAddr: cbAddr, cbToken: cbToken, lg: c.Logger()}
	// 工具进度回传出口(C1):外部进程经回调通道 progress/record 回来 ⇒ 宿主按令牌
	// 还原归属(会话 + 模型侧 call id)⇒ 发 tool/progress 事件(只走 UI 通道)。
	cb.SetProgressSink(b.handleProgress)
	if err := b.loadEntries(); err != nil {
		cbClose()
		return nil, err
	}
	// 工作区切换事件:宿主 cwd 已 Chdir,重启全部外部工具进程使其继承新 cwd
	// (外部进程启动时 cwd = 宿主当前 cwd,重启后 shell/file 工具在新目录执行)。
	wsSub := c.Subscribe("cwd/workspace-switched", func(ctx context.Context, _ *sdk.Event) error {
		b.reloadAll()
		return nil
	})
	// NOND-M1 第 3 步:宿主侧外部插件控制面(配置改完后重读,免重启)。
	// Provide 失败 = 装配层错误(键冲突),显式返回而非静默跳过。
	if err := c.Provide("ctx.extplugins", sdk.ExternalPlugins(b)); err != nil {
		cbClose()
		return nil, err
	}
	var watchClose func()
	if m != nil && m.Data != nil {
		if w, ok := m.Data["watch"].(bool); ok && w {
			// 目录不存在 = 空插件集(loadEntries 已降级):不监听、不报错——
			// 热更新仅对已存在目录有意义(防止默认开 watch 后空目录拖垮 boot)
			if _, serr := os.Stat(dir); serr == nil {
				_, closeFn, werr := watch.NewWatcher(dir, 300*time.Millisecond, b.onWatchEvent)
				if werr != nil {
					b.closeAll()
					return nil, fmt.Errorf("host-bridge: 监听 %s: %w", dir, werr)
				}
				watchClose = closeFn
			}
		}
	}
	return func() {
		if watchClose != nil {
			watchClose()
		}
		wsSub()
		b.closeAll()
		cbClose()
	}, nil
}

// sandboxEnv 宿主侧**有效**沙箱档位 → 注入外部插件进程的环境。
//
// 为何要注入:插件进程只经回调通道与宿主通信,拿不到 ctx.sandbox 服务;而它内部起的子进程
// (典型是 MCP server —— 第三方代码)需要知道该按什么档位施加内核沙箱。空档位/无沙箱宿主
// → 不注入(对端按“未注入”处理,不得假定档位)。
//
// 现取不缓存:policy-guard 可能晚于本插件启动(装配顺序无保证),且档位运行中可变。
func (b *Bridge) sandboxEnvFor(mode, root string) []string {
	if mode == "" {
		return nil
	}
	return []string{"GAH_EXT_SANDBOX_MODE=" + mode, "GAH_EXT_SANDBOX_ROOT=" + root}
}

func (b *Bridge) sandboxEnv() []string {
	mode, root := b.sandboxModeRoot()
	return b.sandboxEnvFor(mode, root)
}

// sandboxModeRoot **全局**有效档位与工作根(无沙箱宿主/未联动 → 双双为空)。
//
// 它现在是**兜底**:真正的进程档由 desiredTier(hint 优先)决定 —— hint 来自本次调用的
// 会话档 + 角色收紧 + 委派快照 + 隔离工作根(见 pluginsandbox.go 的 desiredTier)。
// 命令路径(sdk.CommandSpec.Run 不带 ctx)与启动兜底仍用这一份。
// 现取不缓存 —— 档位运行中可变。
func (b *Bridge) sandboxModeRoot() (mode, root string) {
	if b.hostCtx == nil {
		return "", ""
	}
	var sbx sdk.Sandbox
	if err := b.hostCtx.Inject("ctx.sandbox", &sbx); err != nil || sbx == nil {
		return "", ""
	}
	// 取**有效**档(含审批联动与角色收紧)。此前读的是声明档 `Mode()` —— 于是
	// `approval=strict` + `sync=true` 把有效沙箱压成 read-only 时,外部插件进程的内核
	// 白名单仍按 workspace-write 构造 ⇒ 插件自己选定的写落点(不经工具参数、协作层看不见,
	// 正是内核层存在的理由)照样可写。
	//
	// 这里的"拿不到调用方 ctx"只影响**兜底**范围:工具调用路径取的是本次调用的 hint
	// (会话档 + 委派快照 + 隔离根,见 desiredTier),本函数只服务命令路径与启动兜底
	// —— 命令插件没有 ctx(sdk.CommandSpec.Run(args)),这是如实的既有边界。
	return string(sdk.EffectiveSandboxModeFor(context.Background(), sbx)), sbx.Root()
}

// pluginInstance 一个外部插件**进程实例**:同一 (路径,角色) 按沙箱上下文分桶并存。
//
// 为什么要分桶(2026-10-24 方案 A):进程级内核 profile 是启动时静态串(seatbelt/Landlock
// 都不可改),而"该按哪一档"由**调用方会话**决定(会话档 + 角色收紧 + 委派快照 + 隔离根)。
// 只有一个实例时,异档只能重建(方案 B):两个页签不同档交替调用就会反复冷启动,并丢掉
// 插件进程内状态。现在每个「档位 + 工作根」组合各一个实例 —— 同档复用、异档另起,
// 进程档永远等于**本次调用**的期望档。
type pluginInstance struct {
	// mode/root 本实例启动时的档位与工作根(= 桶键,见 tierKey)。
	mode, root string
	// wrapped 本进程是否真被内核包装(平台不支持 / 显式关闭 / 全权档 → false;
	// 此时 mode/root 仍照实记录,因为它们同时是注入给插件的 GAH_EXT_SANDBOX_*)。
	wrapped bool
	client  *rpc.Client
	kill    sdk.Disposer
	// lastUsed 最近一次被路由使用(unix nano):回收时"保留最近使用的那几档"。
	lastUsed atomic.Int64
	// inflight 正在执行中的调用数:**有调用在跑的实例不回收** —— 长耗时工具(MCP 常声明
	// 120s)跑到一半被"空闲回收"掐掉,用户看到的是"外部插件不可达",而它是被我们自己杀的。
	inflight atomic.Int32
	// respawnAt 崩溃重建节流(60s 防循环);受 b.mu 保护。
	respawnAt time.Time
}

// touch 记录一次使用(回收排序依据)。
func (i *pluginInstance) touch() {
	if i != nil {
		i.lastUsed.Store(time.Now().UnixNano())
	}
}

// maxIdleInstances 同一 (路径,角色) 除**当前档**之外最多再保留几个其它档实例。
//
// 2 ⇒ 每个插件最坏 3 个进程(正好覆盖 read-only / workspace-write / full-access 三档),
// 当前 1–4 件外部插件 ⇒ ≤12 进程。必须设上限:桶键含工作根,不设的话实例数会随
// worktree 数量无界增长 —— 那是"孤儿进程拿着旧档的写权"的另一种形态。
const maxIdleInstances = 2

// extEntry 一个外部插件条目(= 一件插件;内部按沙箱上下文持 1..N 个进程实例)。
//
// **注册只做一次**:工具/命令代理(tools/commands)与档位无关,注册表里永远只有它们;
// 实例只是代理背后的进程(见 toolRPCClient.Execute → Bridge.instanceFor)。
type extEntry struct {
	// role 本条目承担的角色(= 配置文件里的插件 id,如 "tool-basic")。
	// 2026-10-02 瘦身:一个二进制可提供多个角色(见 rolesOf/--roles),条目按
	// 「路径 + 角色」寻址,否则四个角色共用一个文件时无法分别开关/重载。
	role     string
	path     string
	tools    map[string]*toolRPCClient
	commands map[string]*commandRPCClient // M14 外部命令(可空)
	unreg    sdk.Disposer                 // 聚合注销(全部工具+命令;每件插件只注册一次)
	proto    int                          // 0 未知 / 1 旧单工具协议 / 2 新多工具协议
	// insts 进程实例表,键 = tierKey(mode, root)。零值未初始化时按单桶处理(空键)。
	insts map[string]*pluginInstance
}

// instancesLocked 取该条目的实例快照(调用方须持 b.mu)。
func (e *extEntry) instancesLocked() []*pluginInstance {
	out := make([]*pluginInstance, 0, len(e.insts))
	for _, inst := range e.insts {
		out = append(out, inst)
	}
	return out
}

// drainInstancesLocked 摘走全部实例并清空表(调用方须持 b.mu):关进程在锁外做,
// kill 是优雅等待(每实例最长 2s),持 b.mu 会让所有调用阻塞。
func (e *extEntry) drainInstancesLocked() []*pluginInstance {
	out := e.instancesLocked()
	e.insts = map[string]*pluginInstance{}
	return out
}

// evictSiblingsLocked 回收超出保留数的其它档实例(调用方须持 b.mu;kill 在锁外做)。
// 保留 keep(当前档)+ 最近使用的 maxIdleInstances 个,其余返回给调用方关闭。
func (e *extEntry) evictSiblingsLocked(keep string) []*pluginInstance {
	type cand struct {
		key  string
		inst *pluginInstance
		used int64
	}
	others := make([]cand, 0, len(e.insts))
	for k, inst := range e.insts {
		if k == keep {
			continue
		}
		if inst.inflight.Load() > 0 {
			// 有调用在跑 ⇒ 不当"空闲"候选(宁可暂时超上限,也不杀正在工作的进程)。
			continue
		}
		others = append(others, cand{k, inst, inst.lastUsed.Load()})
	}
	if len(others) <= maxIdleInstances {
		return nil
	}
	sort.Slice(others, func(i, j int) bool { return others[i].used > others[j].used })
	var victims []*pluginInstance
	for _, c := range others[maxIdleInstances:] {
		victims = append(victims, c.inst)
		delete(e.insts, c.key)
	}
	return victims
}

// Bridge 外部插件目录管理(扫描/重载/关闭/崩溃拉起)。
type Bridge struct {
	// rejects 被拒绝加载的插件(白名单/探测);供 API 暴露,免得表现成「插件不见了」。
	rejects []sdk.RejectedPlugin
	dir     string
	tools   sdk.ToolRegistry
	cmds    sdk.CommandRegistry // M14 可选(ctx.commands;nil = 外部命令不注册)
	hostCtx sdk.Ctx             // 宿主 Ctx(现取 ctx.sandbox 用;nil = 单测直连)
	cbAddr  string              // 宿主回调通道地址(GAH_CB_ADDR 注入外部进程)
	cbToken string              // M7 鉴权 token(GAH_CB_TOKEN 注入外部进程,回传校验)
	lg      *slog.Logger        // P3 软降级日志(sdk.Ctx.Logger();nil 时兜底 slog.Default)
	mu      sync.RWMutex
	// 键 = entryKey(路径 + 角色):一个二进制提供多角色时,每角色一个条目(可分别开关/重载)。
	// 一个条目内部的**进程实例**再按沙箱上下文分桶(见 extEntry.insts)。
	entries map[string]*extEntry
	// reloadMu 串行化 reload(文件监听 / 工作区切换 / ctx.extplugins.Reload 三处入口并发时,
	// 同一路径不得双载:否则先载的实例被后载覆盖且永不回收 = 进程泄漏 + 工具双注册残留)。
	reloadMu sync.Mutex
	// closed 卸载标记:closeAll 之后不得再 respawn(否则崩溃重启与卸载撞车时,
	// 外部进程与工具注册永久残留 → 违反"卸载即撤销")。
	closed bool
	// progOwners 进度归属表(令牌 → 会话/模型侧 call id/工具名;C1 跨进程回传)。
	// 令牌由宿主随机发放:插件只能回传"这次调用的增量",不能指定别的归属。
	progOwners map[string]progOwner
	progMu     sync.Mutex
}

// logErr 记录外部插件加载失败(P3 软降级:不拖垮 boot,但信息不丢失)。
func (b *Bridge) logErr(msg string, kv ...any) {
	lg := b.lg
	if lg == nil {
		lg = slog.Default()
	}
	lg.Error(msg, kv...)
}

// logInfo 记录非故障事件(插件自述空闲等)。与 logErr 分开:未使用某功能不是错误,
// 不该在用户看到的启动日志里呈现为失败。
func (b *Bridge) logInfo(msg string, kv ...any) {
	lg := b.lg
	if lg == nil {
		lg = slog.Default()
	}
	lg.Info(msg, kv...)
}
