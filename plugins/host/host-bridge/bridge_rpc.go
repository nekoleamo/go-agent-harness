// 本文件:RPC 调用面 —— 超时、工具/命令客户端、错误判定与路径辅助。
package hostbridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/rpc"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// defDTO 外部工具定义载荷(两侧共用:serve.go 序列化、bridge.go 反序列化——
// 单一类型避免字段漂移;旧单工具协议则由 sdk.ToolDefinition 直接反序列化)。
type defDTO struct {
	Name        string          `json:"Name"`
	Description string          `json:"Description"`
	InputSchema map[string]any  `json:"InputSchema"`
	TimeoutMs   int64           `json:"TimeoutMs"`
	PathParams  []sdk.PathParam `json:"PathParams,omitempty"` // 路径参数能力声明(透传给宿主裁决)
	// ApprovalTargetParam 代理工具的「真实目标参数名」(透传给宿主审批;NOND-M1-3b)。
	ApprovalTargetParam string `json:"ApprovalTargetParam,omitempty"`
	// 以下两项同理透传(路径裁决用,2026-09-27 审计 F2;见 sdk.ToolDefinition)。
	PathParamsDeclared bool   `json:"PathParamsDeclared,omitempty"` // 显式声明"无路径参数":跳过推断与值级兜底
	ProxyArgsParam     string `json:"ProxyArgsParam,omitempty"`     // 代理工具的内层参数对象字段名
}

// rpcTimeout 默认外部 RPC 调用超时(崩溃隔离:死进程快速失败而非死等)。
const rpcTimeout = 3 * time.Second

// cancelRPCTimeout 取消 RPC 自身的超时(取消是尽力而为:插件无响应也不能拖住调用方)。
const cancelRPCTimeout = 2 * time.Second

// callSeq 外部调用序号(CallID 组成部分;同插件内唯一即可,无需全局唯一)。
var callSeq atomic.Uint64

// nextCallID 生成本次调用标识:插件名 + 序号(插件侧登记/取消都只按字符串匹配)。
func nextCallID(path string) string {
	return fmt.Sprintf("%s#%d", filepath.Base(path), callSeq.Add(1))
}

// pluginSideTimeoutMs 传给插件侧的执行超时:取宿主超时的 ~80%,让插件在正常超时下
// 先自行结束并回明确错误;宿主侧 100% 计时 + Cancel 兜底(处理忽略 ctx 的工具)。
func pluginSideTimeoutMs(host time.Duration) int64 {
	return int64(host/time.Millisecond) * 8 / 10
}

// cancelCall 尽力中断插件侧运行中的调用(旧插件无 Cancel 方法 → 方法缺失,静默忽略)。
func cancelCall(cl *rpc.Client, callID string) {
	if cl == nil || callID == "" {
		return
	}
	var ok bool
	_ = rpcCall(cl, "Plugin.Cancel", &CancelArgs{CallID: callID}, &ok, cancelRPCTimeout)
}

// rpcTimeoutOf 超时计算:声明毫秒 >0 用之,否则全局默认(工具/命令共用)。
func rpcTimeoutOf(ms int64) time.Duration {
	if ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return rpcTimeout
}

// rpcTimeoutFor 工具级超时覆写(P0-2):定义声明 timeout_ms 则用之,否则全局默认。
func rpcTimeoutFor(def sdk.ToolDefinition) time.Duration { return rpcTimeoutOf(def.TimeoutMs) }

// rpcCall 带超时/可取消的 RPC 调用(工具/命令共用;返回调用错误,连接类判定由调用方负责)。
// 用 net/rpc 异步 Go(自带 done channel)而非另起 goroutine 包同步 Call:
// 后者在超时路径会把 goroutine 永久阻塞在 channel 上(泄漏到插件进程退出)。
func rpcCall(cl *rpc.Client, method string, args any, reply any, timeout time.Duration) error {
	if cl == nil {
		return fmt.Errorf("rpc 调用 %s: 连接不存在", method)
	}
	call := cl.Go(method, args, reply, make(chan *rpc.Call, 1))
	if timeout <= 0 {
		<-call.Done
		return call.Error
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-call.Done:
		return call.Error
	case <-timer.C:
		return fmt.Errorf("rpc 调用 %s 超时(>%s)", method, timeout)
	}
}

// rpcCallCtx rpcCall 的可取消版本(⑥):ctx 取消 / 超时 → 先发 Cancel RPC 中断插件侧执行,
// 再把取消/超时错误回传调用方。不等待插件回复(响应写入带缓冲的 done channel,不泄漏
// goroutine——同 rpcCall 纪律);cancelFn 为 nil 时退化为纯超时(旧路径语义)。
func rpcCallCtx(ctx context.Context, cl *rpc.Client, method string, args, reply any, timeout time.Duration, cancelFn func()) error {
	if cl == nil {
		return fmt.Errorf("rpc 调用 %s: 连接不存在", method)
	}
	abort := func(err error) error {
		if cancelFn != nil {
			cancelFn()
		}
		return err
	}
	if timeout <= 0 {
		call := cl.Go(method, args, reply, make(chan *rpc.Call, 1))
		select {
		case <-call.Done:
			return call.Error
		case <-ctx.Done():
			return abort(ctx.Err())
		}
	}
	call := cl.Go(method, args, reply, make(chan *rpc.Call, 1))
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-call.Done:
		return call.Error
	case <-timer.C:
		return abort(fmt.Errorf("rpc 调用 %s 超时(>%s)", method, timeout))
	case <-ctx.Done():
		return abort(ctx.Err())
	}
}

// rpcClientOnly 已随传输层自建而移除:startPluginRPC 直接返回 *rpc.Client(旧版经
// go-plugin 的 Client() 钩子取回同一对象)。

// toolRPCClient 实现 sdk.Tool(经 RPC 转发;连接错误触发自动拉起)。def 为注册时快照。
//
// **它是代理,不是实例**:注册表里永远只有这一个对象,每次调用按本次 ctx 的沙箱上下文
// 选进程实例(见 Bridge.instanceFor)。分桶若在注册侧展开成"每档一个工具对象",同名注册
// 就会冲突(非静默:记警告并跳过)⇒ 表现为"工具莫名少一半"。
type toolRPCClient struct {
	br   *Bridge
	path string
	role string // 多角色二进制里的角色(= 插件 id);空 = 单角色(老行为)
	name string
	def  sdk.ToolDefinition
}

func (t *toolRPCClient) Definition() sdk.ToolDefinition {
	return t.def
}

func (t *toolRPCClient) Execute(ctx context.Context, args string) (any, error) {
	// 按**本次调用**的有效档(hint = 会话档 + 角色收紧 + 委派快照 + 隔离根)选进程实例:
	// 同档复用,异档另起(见 pluginsandbox.go 的 instanceFor)。这条取代了"异档重建进程"
	// —— 重建会反复冷启动并丢掉插件进程内状态,而进程档本身是不可变的(profile 静态串)。
	sbMode, sbRoot := sandboxHintFields(ctx)
	mode, root := t.br.desiredTier(sbMode, sbRoot)
	inst, aerr := t.br.instanceFor(t.path, t.role, mode, root)
	if aerr != nil {
		if errors.Is(aerr, errPluginNotLoaded) {
			return map[string]any{"error": "外部插件重建中(崩溃自动拉起)"}, nil
		}
		// 拉起失败(重启/握手被拒/刚被卸载):结构化错误,不中断回合。
		return map[string]any{"error": "外部插件不可用: " + aerr.Error()}, nil
	}
	cl := inst.client
	if cl == nil {
		return map[string]any{"error": "外部插件重建中(崩溃自动拉起)"}, nil
	}
	// 标记在用:回收路径据此跳过本实例(见 pluginInstance.inflight)
	inst.inflight.Add(1)
	defer inst.inflight.Add(-1)
	timeout := rpcTimeoutFor(t.def)
	// 调用方 ctx 的截止时间收紧超时(不另起 goroutine 包装同步 Call:超时路径会
	// 永久泄漏 goroutine——与 rpcCall 注释同一纪律)。
	if dl, ok := ctx.Deadline(); ok {
		if until := time.Until(dl); until > 0 && until < timeout {
			timeout = until
		}
	}
	if err := ctx.Err(); err != nil {
		return map[string]any{"error": "外部插件调用取消 " + err.Error()}, nil
	}
	var reply ExecReply
	callID := nextCallID(t.path)
	cancelFn := func() { cancelCall(cl, callID) }
	// 进度归属登记(C1):外部工具的增量输出经回调通道回传,归属(会话 + 模型侧 call id)
	// 只有宿主知道 ⇒ 宿主发令牌、插件原样带回。调用结束即注销(迟到块无处可挂)。
	//
	// 归属取自 ctx 里的上报出口(agent-loop 装的):它闭包捕获那一回合的 ctx,
	// 于是会话/调用 id/序号都在里面,宿主不必再抄一遍归属口径(抄一遍就会漂)。
	progToken := ""
	if rep, ok := sdk.ToolProgressReporterFrom(ctx); ok && rep != nil {
		progToken = randomToken()
		t.br.registerProgress(progToken, rep, t.name)
		defer t.br.unregisterProgress(progToken)
	}
	// 有效档位随调用下传(见 sdk.SandboxHint):外部插件进程拿不到 ctx.sandbox 服务,
	// 档位联动对它不可见 —— 无此字段则插件只能退回协作式控制。
	err := rpcCallCtx(ctx, cl, "Plugin.ExecuteNamed",
		&ExecNamedArgs{Name: t.name, JSONArgs: args, CallID: callID, TimeoutMs: pluginSideTimeoutMs(timeout), SandboxMode: sbMode, WorkspaceRoot: sbRoot, ProgressToken: progToken},
		&reply, timeout, cancelFn)
	if err != nil && isMethodMissing(err) {
		// 旧单工具协议回退(CallID 对旧插件无效:字段被忽略,行为不变)
		err = rpcCallCtx(ctx, cl, "Plugin.Execute",
			&ExecArgs{JSONArgs: args, CallID: callID, TimeoutMs: pluginSideTimeoutMs(timeout), SandboxMode: sbMode, WorkspaceRoot: sbRoot, ProgressToken: progToken},
			&reply, timeout, cancelFn)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return map[string]any{"error": "外部插件调用已取消(context canceled): " + t.name}, nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return map[string]any{"error": fmt.Sprintf("外部插件调用超时(>%s): %s", timeout, t.name)}, nil
		}
		if isTimeoutErr(err) {
			return map[string]any{"error": fmt.Sprintf(
				"外部插件调用超时(>%s;长耗时工具应声明 timeout_ms): %s", timeout, t.name)}, nil
		}
		if isConnErr(err) {
			t.br.onDead(t.path, t.role, inst)
			return map[string]any{"error": "外部插件不可达(进程崩溃,自动重建中): " + err.Error()}, nil
		}
		return map[string]any{"error": "外部插件不可达: " + err.Error()}, nil
	}
	if reply.Error != "" {
		return map[string]any{"error": reply.Error}, nil
	}
	// 结果尺寸上限:gob 解码不受限,超大结果会全量进宿主内存(jobs 侧已有 1 MiB 先例)。
	if len(reply.Content) > maxBridgeResult {
		return map[string]any{"error": fmt.Sprintf(
			"外部插件结果超限(%d 字节 > %d):请缩小返回内容", len(reply.Content), maxBridgeResult)}, nil
	}
	var val any
	if err := json.Unmarshal([]byte(reply.Content), &val); err == nil {
		return val, nil
	}
	return reply.Content, nil
}

// sandboxHintFields 把 ctx 上的**有效**沙箱档位转成协议字段(见 sdk.SandboxHint)。
// Mode 为空但有 Root(无沙箱宿主下的调用级工作根)→ 只下传路径基准:对端不得假定档位。
// 两者皆空 → 两字段留空:对端按「未注入」处理。
func sandboxHintFields(ctx context.Context) (mode, root string) {
	h, ok := sdk.SandboxHintOf(ctx)
	if !ok {
		return "", ""
	}
	return string(h.Mode), h.Root
}

// maxBridgeResult 外部插件单次执行结果的字节上限(超出结构化报错,不进内存)。
const maxBridgeResult = 8 << 20

// isTimeoutErr 判定 rpcCall 的超时错误(与连接错误区分:前者不该触发崩溃重建)。
func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return strings.Contains(err.Error(), "超时")
}

// commandRPCClient M14:外部命令的宿主侧代理(经 RPC 转发执行/枚举选项;
// 连接错误触发自动拉起)。def 为注册时声明快照;timeoutMs 为命令声明的超时(0=全局默认)。
type commandRPCClient struct {
	br        *Bridge
	path      string
	role      string // 同 toolRPCClient.role
	name      string
	def       CommandDTO
	timeoutMs int64
}

// instance 命令路径的进程实例。命令**没有 ctx**(sdk.CommandSpec.Run(args) 不带),拿不到
// 会话/快照 hint ⇒ 只能按全局有效档选桶。这是既有边界(会话档对"外部命令进程"不生效),
// 与工具路径分开写明,免得以后误以为漏了。
func (c *commandRPCClient) instance() (*pluginInstance, error) {
	mode, root := c.br.sandboxModeRoot()
	return c.br.instanceFor(c.path, c.role, mode, root)
}

// spec 构造 sdk.CommandSpec(DTO 级联转 ArgLevel:Enum 级→Options 经 RPC 求值,
// FreeArgs 级→静态参数名;TUI 提示/help/选择器零改动自动生效)。
func (c *commandRPCClient) spec() sdk.CommandSpec {
	return sdk.CommandSpec{
		Name:  c.def.Name,
		Usage: c.def.Usage,
		Desc:  c.def.Desc,
		Run:   c.run,
		Args:  c.args(),
	}
}

// run 命令执行(宿主 TUI 线程同步 + RPC 超时保护:死进程/慢命令不阻塞 UI;
// 输出文本+结构化错误,连接错误触发自动拉起)。
func (c *commandRPCClient) run(args []string) (string, error) {
	inst, aerr := c.instance()
	if aerr != nil {
		if errors.Is(aerr, errPluginNotLoaded) {
			return "", errors.New("外部命令插件重建中(崩溃自动拉起)")
		}
		return "", errors.New("外部命令插件不可用: " + aerr.Error())
	}
	inst.inflight.Add(1)
	defer inst.inflight.Add(-1)
	timeout := rpcTimeoutOf(c.timeoutMs)
	var reply ExecReply
	err := rpcCall(inst.client, "Plugin.RunCommand", &RunCommandArgs{Name: c.name, Args: args}, &reply, timeout)
	if isConnErr(err) {
		c.br.onDead(c.path, c.role, inst)
		return "", errors.New("外部命令插件不可达(进程崩溃,自动重建中): " + err.Error())
	}
	if err != nil {
		return "", errors.New("外部命令插件不可达: " + err.Error())
	}
	if reply.Error != "" {
		return reply.Content, errors.New(reply.Error)
	}
	return reply.Content, nil
}

// args 级联声明:DEF 每级 Enum→sdk.ArgLevel.Options(经 CommandOptions RPC);
// FreeArgs 非空→自由级;皆空→无定义级(直接执行)。
func (c *commandRPCClient) args() []sdk.ArgLevel {
	levels := make([]sdk.ArgLevel, 0, len(c.def.Args))
	for i, d := range c.def.Args {
		if d.Enum {
			levels = append(levels, sdk.ArgLevel{Options: func(picked []string) []sdk.Option {
				return c.enumOptions(i, picked)
			}})
			continue
		}
		if len(d.FreeArgs) > 0 {
			free := d.FreeArgs
			levels = append(levels, sdk.ArgLevel{FreeArgs: func([]string) []string { return free }})
			continue
		}
		levels = append(levels, sdk.ArgLevel{})
	}
	return levels
}

// enumOptions 枚举级选项(经 RPC 求值 + 超时保护;失败/连接断开/超时 = nil 无选项,
// 选择器直接执行,不阻塞 UI)。
func (c *commandRPCClient) enumOptions(level int, picked []string) []sdk.Option {
	inst, aerr := c.instance()
	if aerr != nil {
		return nil
	}
	inst.inflight.Add(1)
	defer inst.inflight.Add(-1)
	var raw string
	err := rpcCall(inst.client, "Plugin.CommandOptions", &CmdOptionsArgs{Name: c.name, Level: level, Picked: picked}, &raw, rpcTimeoutOf(c.timeoutMs))
	if isConnErr(err) {
		c.br.onDead(c.path, c.role, inst)
		return nil
	}
	if err != nil || raw == "" {
		return nil
	}
	var opts []sdk.Option
	if json.Unmarshal([]byte(raw), &opts) != nil {
		return nil
	}
	return opts
}

// isExternalPluginBin 外部插件二进制文件名识别:tool-*(工具/工具+命令)
// 或 cmd-*(纯命令插件,M14 后)。
func isExternalPluginBin(name string) bool {
	return strings.HasPrefix(name, "tool-") || strings.HasPrefix(name, "cmd-")
}

// isMethodMissing 协议方法不存在(旧插件回退信号)。
func isMethodMissing(err error) bool {
	return err != nil && strings.Contains(err.Error(), "can't find method")
}

// isConnErr 判定连接类错误(进程死亡/连接关闭/EOF),非插件业务错误。
func isConnErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, rpc.ErrShutdown) || errors.Is(err, io.EOF) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "connection") || strings.Contains(msg, "EOF") ||
		strings.Contains(msg, "shut down")
}

// pluginHome 运行时数据根(GAH_HOME 恒设;空仅嵌入/单测 → TempDir,~/.gah 兜底已弃用)。
func pluginHome() string { return sdk.Home() }

// randomToken M7:回调通道握手 token(本进程随机,防本机任意进程连回调)。
func randomToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("tok-%d", time.Now().UnixNano()) // 兜底:时间戳(非安全场景足够)
	}
	return hex.EncodeToString(b)
}

// relToRoot 相对工作区路径(与 tool-files.relPath 同口径:取不到/在根外回退空串)。
// 外部进程工具没有沙箱根,Rel 只能由宿主补算;空串时呈现端回落用绝对路径。
func relToRoot(sb sdk.Sandbox, p string) string {
	if sb == nil || sb.Root() == "" || p == "" {
		return ""
	}
	root := filepath.Clean(sb.Root())
	rel, err := filepath.Rel(root, filepath.Clean(p))
	if err != nil || strings.HasPrefix(rel, "..") {
		return ""
	}
	return filepath.ToSlash(rel)
}
