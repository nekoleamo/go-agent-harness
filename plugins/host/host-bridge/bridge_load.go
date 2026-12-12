// 本文件:扫描外部插件目录、信任校验、探测角色、按档装配进程(加载侧)。
package hostbridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/nekoleamo/go-agent-harness/internal/plugintrust"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// loadEntries 扫描目录并加载 tool-* 二进制。P3 软降级:
// - 目录不存在 = 空插件集(未安装/已卸载),WARN 跳过,boot 继续;
// - 目录存在但不可读 = 装配层错误,显式失败;
// - 单个外部插件加载失败(缺配置/崩溃/不兼容)记 ERROR 跳过、继续装配;
// 未装上的工具对模型不可见,调用侧已有显式提示,不复拖垮整体 boot。
func (b *Bridge) loadEntries() error {
	if _, err := os.Stat(b.dir); err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("host-bridge: 外部插件目录不可访问 %s: %w", b.dir, err)
		}
		b.logErr("host-bridge: 外部插件目录不存在(空插件集),跳过扫描", "dir", b.dir)
		return nil
	}
	// 候选收集与角色探测**分开**:探测要并行且有总预算(批五 P5),所以「有哪些候选」
	// 必须先于「它们提供什么角色」确定。
	for path, roles := range b.probeRoles(b.candidatesForProbe()) {
		for _, role := range roles {
			e, lerr := b.loadOne(path, role)
			if lerr != nil {
				if errors.Is(lerr, errPluginIdle) {
					// 插件自述空闲(如 tool-mcp 未配置任何 server):记 INFO 并**继续下一个角色**。
					//
					// 「继续」而不是「返回」:合并成一个二进制之前,每个角色是各自的文件,
					// 空闲只影响自己那份;合成之后一个文件里有四个角色,这里若 return,
					// **排在后面没参与的角色会被前一个角色的空闲顺带掐掉**(实测:tool-mcp
					// 没配 server ⇒ tool-subagent/tool-workflow 的工具整组消失,而日志
					// 只有一行 INFO,看着像「本来就没装」)。合成二进制必须自己守住这条边界。
					b.logInfo("host-bridge: 外部插件角色未参与(自述空闲)", "path", path, "role", role, "reason", lerr)
					continue
				}
				b.logErr("host-bridge: 跳过加载失败的外部插件角色", "path", path, "role", role, "err", lerr)
				b.rejectLoad(path, role, lerr)
				continue
			}
			unreg := b.registerAll(e)
			b.mu.Lock()
			e.unreg = unreg
			e.path = path
			b.entries[entryKey(path, role)] = e
			b.mu.Unlock()
		}
	}
	return nil
}

// 探测预算(批五 P5)。三项各自有上限,任何一项都不会让启动无界等待。
const (
	// rolesProbeConcurrency 并行探测的并发上限。
	//
	// 不是越高越好:每个探测是一次 exec,几百个并发会先把 CPU 与 fd 吃光,
	// 那与“启动很慢”是同一种故障,只是换了个形态。
	rolesProbeConcurrency = 8
)

// rolesProbeTimeout 单个二进制的**角色探测**超时(2026-10-03 从 capsProbeTimeout 拆出)。
//
// 为什么必须与 caps 探测**分开**:两者的超时后果方向相反 —— 角色探测超时 ⇒ 多角色二进制
// 整个失效(功能降级);能力探测超时 ⇒ 丢掉作者的能力声明(安全/性能降级)。共用一个常量
// 意味着「为了修一个而调大另一个」,而那个另一个**恰恰不该被调大**(见 capsProbeTimeout)。
//
// 为什么是 10s:它只为「打印一行 JSON」而跑,代价**只付在「这个二进制确实慢」的情况**,
// 而那种情况现在付的代价是「插件不加载」—— 用启动时间换功能可用,划算。
// 对照:启动整个插件并枚举全部定义的手持 30s(handshakeTimeout),比例不再是 1:10。
//
// 声明成 var 而不是 const:**超时分支是本批最难测的一条**(要真的让探测跑不完),
// 而「造一个睡 11 秒的桩」会让单测变成 11 秒起步 —— CI 上那是不可接受的。
// 可调的超时是这里唯一诚实的测试缝(与 rolesProbeBudget 同款理由)。
var rolesProbeTimeout = 10 * time.Second

// rolesProbeBudget 全部探测的**总**时限。
//
// 为什么要有总预算而不只是并发:并发的总耗时 ≈ 串行/并发,候选一多照样涨。
// 总预算是唯一能把“启动耗时”与“候选数”解耦的东西。
//
// 声明成 var 而不是 const:超预算那条路径是**最难测的**(要真的在 goroutine 还在跑的
// 时候就去遍历返回值),靠「造足够多的慢候选」去撞那个窗口不可靠 —— 实测第一版
// 撞不出来,于是一个真 bug 躲过了整轮门禁。可调的预算是这里唯一诚实的测试缝。
//
// **必须 > rolesProbeTimeout**,否则 `time.After(rolesProbeBudget)` 会早于**任何**一次探测
// 完成就返回 ⇒ 预算机制事实上失效(每次都「只探测了少数几个」)。这条不变量由
// TestProbeBudgetExceedsSingleTimeout 钉住。
var rolesProbeBudget = 20 * time.Second

// probeRoles 并行问每个候选提供哪些角色;总预算用尽时**如实上报**被舍掉的那些。
//
// 为什么不能静默截断(批五 P5 的核心):一个用户装了 50 个真插件,只有前 8 个被探测,
// 后面 42 个静默不加载 —— 症状是「我明明装了,它就是没出现」,而日志一行都没有。
// 截断必须**明说**,让用户能自己决定是清目录还是调预算。
func (b *Bridge) probeRoles(cands []string) map[string][]string {
	out := make(map[string][]string, len(cands))
	if len(cands) == 0 {
		return out
	}
	sem := make(chan struct{}, rolesProbeConcurrency)
	// uncertainPaths 探测超时(=「没测出来」)的候选:降级照旧,但必须**留痕**。
	var uncertainPaths []string
	var wg sync.WaitGroup
	// out 被并发写 ⇒ 必须有锁。多 goroutine 写 map 会直接 crash(不是「偶尔错」),
	// 而这条路径只在**启动时**跑一次,崩了就是「gah 起不来」,没有第二次机会。
	var mu sync.Mutex
	for _, c := range cands {
		wg.Add(1)
		go func(path string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			roles, uncertain := rolesOf(path)
			mu.Lock()
			out[path] = roles
			if uncertain {
				uncertainPaths = append(uncertainPaths, path)
			}
			mu.Unlock()
		}(c)
	}
	waited := make(chan struct{})
	go func() { wg.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(rolesProbeBudget):
		// 到点:已完成的照常用,剩下的**如实上报**。
		mu.Lock()
		done := len(out)
		mu.Unlock()
		if skipped := len(cands) - done; skipped > 0 {
			b.logErr("host-bridge: 外部插件角色探测超出总预算,只探测了部分候选",
				"dir", b.dir, "total", len(cands), "probed", done, "skipped", skipped,
				"budget", rolesProbeBudget.String(),
				"hint", "目录里可能有名字像插件的构建产物;清理后重试,或把它们挪出 "+b.dir)
		}
	}
	snap := snapshotRoles(out, &mu)
	// 探测超时(**没测出来**)必须留痕 —— 降级本身是兼容的,但「这台机器上有个二进制
	// 我们没测准」这件事原本是**完全无声**的:多角色插件会以缺角色参数的方式失败,
	// 而日志里只有插件自己打的用法提示,与真实原因毫无关系。
	//
	// 报 WARN 而不是 ERROR:插件**仍然加载了**(单角色情形),这不是故障;
	// 但多角色情形会加载失败,那时的 ERROR 由 loadOne 那条给出。
	if len(uncertainPaths) > 0 {
		sort.Strings(uncertainPaths)
		b.logInfo("host-bridge: 部分外部插件的角色探测超时,已按单角色启动(不确定是不是多角色插件)",
			"dir", b.dir, "timeout", rolesProbeTimeout.String(), "uncertain", uncertainPaths)
	}
	return snap
}

// snapshotRoles 在锁内复制一份返回(**不是**直接返回内部 map)。
//
// 超预算时那些 goroutine **仍在跑**:直接返回 out 之后,调用方
// `for path, roles := range probeRoles(...)` 会与它们并发写同一张 map ⇒
// Go 的 `concurrent map iteration and map write` **fatal**(不可 recover)。
//
// 而这条路径**只在超预算时触发** —— 也就是「目录里堆了一堆假 tool-*」那一种,
// 恰好是本功能要处理的情形。
//
// 为什么单独抽成函数:这个崩溃**没法做成确定性用例** —— 它要求「写」恰好落在「遍历」
// 期间,而单次 range 只要微秒级;实测把消费窗口人为拉长到数秒,在这台机器上仍然
// 撞不出来(单次 exec 的开销在 200~600ms 之间浮动,时序不可控)。于是与其留一条
// 「看着覆盖了、实则对着有 bug 的实现也照样绿」的 placebo 用例,不如把**机制**抽出来
// 直接钉住:快照必须是**另一张表**(见 snapshotRoles 的单测)。
func snapshotRoles(out map[string][]string, mu *sync.Mutex) map[string][]string {
	mu.Lock()
	defer mu.Unlock()
	snap := make(map[string][]string, len(out))
	for k, v := range out {
		snap[k] = v
	}
	return snap
}

// candidatesForProbe 收集要加载的外部插件二进制(已停用的滤掉,顺序稳定)。
//
// 为什么单独一个函数(批五 P5):探测要**并行且有总预算**,所以「有哪些候选」必须先于
// 「它们提供什么角色」确定。合成一个函数就没法在测试里直接验证「停用的项不进候选」——
// 而那正是顺带修好的一件事:原顺序下一个已停用的插件也要先花 3s 探测才被跳过,
// 而"停用"的意义正是让它别给启动添麻烦。
//
// 原来的形状是「边走边串行探测」:每个候选跑一次 3s 超时的 rolesOf。100 个假 `tool-*`
// ⇒ 最坏 ~300s 启动,表现为「gah 卡在启动」。这不是理论值:文件名带 tool- 前缀的构建产物
// 并不罕见(把别的项目的 out/ 拷进来)。
func (b *Bridge) candidatesForProbe() []string {
	var cands []string
	_ = filepath.WalkDir(b.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			b.logErr("host-bridge: 扫描路径失败,跳过", "path", path, "err", err)
			return nil
		}
		if d.IsDir() || !isExternalPluginBin(d.Name()) {
			return nil
		}
		// 停用(批二):用户主动关掉的一个二进制,**不启动**。
		// 判据是二进制基名(不是角色名):一个 tool-kit 提供四个角色,用户的心智单位是「一件」。
		// 现读而不缓存:停用可能来自面板或另一个 gah 实例,缓存过期会变成
		// 「我明明点了停用,插件还在」—— 而那正是止损手段最不能失效的时刻。
		if b.disabledNow(externalPluginName(path)) {
			return nil
		}
		cands = append(cands, path)
		return nil
	})
	sort.Strings(cands) // 顺序稳定 ⇒ 预算截断时「被舍掉的是哪些」可复现
	return cands
}

// verifyTrust 白名单校验(见 internal/plugintrust)。返回错误 = 拒绝加载。
//
// 为什么每次现读而不是启动时读一次:登记动作(`gah -install-plugin` / `-trust-plugin`)
// 之后用户期望「下次调用就生效」,而外部插件的加载本来就是 per-call 可重入的(loadOne)。
// 清单很小,读它比维护一个可能过期的缓存便宜得多 —— 而缓存过期会变成「我明明登记过了」。
func (b *Bridge) verifyTrust(path string) error {
	list, err := plugintrust.Load(b.dir)
	if err != nil {
		// 清单本身坏了(有坏行 / 是空的):**整体不放行**并显式报错。
		// 这比「退回不校验」安全 —— 后者会把一份坏清单变成无声的全面放行。
		return err
	}
	if !list.Enforced() {
		trustWarnOnce.Do(func() {
			b.logInfo("host-bridge: 外部插件未做哈希校验(" + plugintrust.FileName +
				" 不存在)。装第三方插件前先登记:gah -install-plugin <repo|目录>")
		})
		return nil
	}
	name := filepath.Base(path)
	sum, err := plugintrust.HashFile(path)
	if err != nil {
		b.reject(path, err)
		return err
	}
	if err := list.Verify(name, sum); err != nil {
		b.reject(path, err)
		return err
	}
	return nil
}

// reject 记一条被完整性闸拒绝的插件。
//
// 日志与 rejected 面**同源写入**(noteReject 不打日志,避免与调用方的日志重复):
// 这条是 ERROR,因为用户此刻**能做什么**(登记/撤登记),不写就会变成「插件莫名消失」。
func (b *Bridge) reject(path string, err error) {
	b.logErr("host-bridge: 外部插件被完整性闸拒绝加载", "path", path, "reason", err.Error())
	b.noteReject(path, err, sdk.RejectedKindTrust)
}

// rejectLoad 记一条「**加载失败**」—— 与白名单无关,信任它也没用。
//
// 为什么要进这个面(2026-10-03):此前加载失败**只写日志**,于是「我装的插件不见了」
// 在面板上是**无解释**的 —— 面板只能显示被完整性闸拦下的那些。用户看到工具整组消失,
// 唯一线索在日志里。这与批四 UI 侧那条「不能静默拒绝」是同一条纪律。
func (b *Bridge) rejectLoad(path, role string, err error) {
	// 带上角色:多角色二进制一个角色加载成功、另一个失败时,只报「tool-kit 加载失败」
	// 会让人以为整个工具都没了,而实际只缺一部分。
	reason := err.Error()
	if role != "" {
		reason = "角色 " + role + " 加载失败:" + reason
	}
	b.noteReject(path, errors.New(reason), sdk.RejectedKindLoad)
}

// noteReject 记一条被拒/加载失败(共用的去重写入)。
func (b *Bridge) noteReject(path string, err error, kind string) {
	name := filepath.Base(path)
	reason := err.Error()
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.rejects {
		if b.rejects[i].Name == name {
			b.rejects[i].Reason = reason
			b.rejects[i].Kind = kind
			return
		}
	}
	b.rejects = append(b.rejects, sdk.RejectedPlugin{Name: name, Reason: reason, Kind: kind})
}

// Rejected sdk.RejectedPlugins 实现:被拒绝加载的插件清单(稳定排序)。
func (b *Bridge) Rejected() []sdk.RejectedPlugin {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]sdk.RejectedPlugin, len(b.rejects))
	copy(out, b.rejects)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// trustWarnOnce 「未启用白名单」的一次性提示(别每次加载都刷一行)。
var trustWarnOnce sync.Once

// loadOne 启动外部插件进程并组装条目(定义枚举 + 协议探测)。
//
// role 非空 = 该二进制提供多个角色,按 `bin <role>` 起(瘦身);为空 = 老行为(无参起)。
func (b *Bridge) loadOne(path, role string) (*extEntry, error) {
	mode, root := b.sandboxModeRoot()
	return b.loadOneTier(path, role, mode, root)
}

// loadOneTier 按**显式档位/根**加载插件(会话档 / 委派快照 / 隔离根)。
// 档位决定两件事:内核 profile(argv 包装)与注入给插件进程的 GAH_EXT_SANDBOX_*(它内部起的
// 长期子进程如 MCP server 用这一份)。两者必须同一档,否则"外层严内层松"。
func (b *Bridge) loadOneTier(path, role, mode, root string) (*extEntry, error) {
	// 白名单校验(2026-10-03):放在**探测之前** —— 探测会 exec 那个文件,而白名单的
	// 全部意义就是「未经你确认的东西不许被执行」。清单不存在 ⇒ 不启用(照旧加载)。
	// 每次 loadOne 现读:用户装完/登记完不必重启,热重载路径也跟着同一口径。
	if err := b.verifyTrust(path); err != nil {
		return nil, err // 记录在 verifyTrust 内(被拒清单与原因同处一处)
	}
	// 能力自报探测必须在 exec **之前**(包装 argv 只能那时定)。探测失败 = 未声明 = 按普通
	// 插件包装(安全侧默认)。自报项只影响**策略面**(数据根白名单/凭据读拒),不再影响包不包。
	caps, capsKnown, capsTimedOut := probeCapabilities(path, role)
	// 超时(而非「插件没有这套声明」)⇒ **必须留痕**:声明被静默丢弃时,
	// `CredentialReadDeny` 关系到凭据目录读拒,丢了它等于安全声明无声消失。
	// 降级方向不动(仍是「按普通插件包装」= 安全侧),要改的是把「丢了什么」说出来。
	if capsTimedOut {
		b.logInfo("host-bridge: 外部插件能力探测超时,按「未声明」处理(若该插件声明过凭据读拒或数据目录,那两项目前不生效)",
			"path", path, "role", role, "timeout", capsProbeTimeout.String())
	}
	dataWrites := b.validDataWrites(path, caps.DataWrites)
	argv, extraEnv, wrapped := b.wrapPluginArgvTier(path, role, caps, capsKnown, dataWrites, mode, root)
	if wrapped {
		b.logInfo("host-bridge: 外部插件已施加内核沙箱", "path", path, "mode", sbDesc(mode), "root", sbDesc(root),
			"cred_read_deny", (capsKnown && caps.CredentialReadDeny) || os.Getenv(pluginCredReadDenyEnv) == "1")
	}
	cl, killFn, se, err := startPlugin(argv, b.cbAddr, b.cbToken, append(b.sandboxEnvFor(mode, root), extraEnv...), b.configEnvFromCaps(caps, capsKnown))
	if err != nil {
		return nil, err
	}
	// 实例按「档位 + 工作根」入桶:同档调用复用,异档另起(见 spawnBucket)。
	inst := &pluginInstance{mode: mode, root: root, wrapped: wrapped, client: cl, kill: killFn}
	inst.touch()
	e := &extEntry{unreg: func() {}, tools: map[string]*toolRPCClient{},
		role: role, path: path, insts: map[string]*pluginInstance{tierKey(mode, root): inst}}
	// 协议探测:新协议(Definitions)优先,旧单工具协议回退;
	// 纯命令插件(cmd-*,无工具)可经 Commands 单独满足加载条件
	raw := ""
	protoOK := false
	if cerr := cl.Call("Plugin.Definitions", struct{}{}, &raw); cerr == nil && raw != "" {
		var multi []defDTO
		if json.Unmarshal([]byte(raw), &multi) == nil && len(multi) > 0 {
			e.proto = 2
			protoOK = true
			for _, d := range multi {
				def := sdk.ToolDefinition{Name: d.Name, Description: d.Description, InputSchema: d.InputSchema, TimeoutMs: d.TimeoutMs, PathParams: d.PathParams, ApprovalTargetParam: d.ApprovalTargetParam, PathParamsDeclared: d.PathParamsDeclared, ProxyArgsParam: d.ProxyArgsParam}
				e.tools[d.Name] = &toolRPCClient{br: b, path: path, role: role, name: d.Name, def: def}
			}
		}
	}
	if !protoOK {
		// 旧协议:单工具
		var defJSON string
		if cerr := cl.Call("Plugin.Definition", struct{}{}, &defJSON); cerr == nil {
			var def sdk.ToolDefinition
			if json.Unmarshal([]byte(defJSON), &def) == nil && def.Name != "" {
				e.proto = 1
				protoOK = true
				e.tools[def.Name] = &toolRPCClient{br: b, path: path, role: role, name: def.Name, def: def}
			}
		}
	}
	// M14 命令声明(可选;旧插件无 Commands 方法 = 空命令集,行为不变)
	cmdOK := false
	cmdRaw := ""
	if cerr := cl.Call("Plugin.Commands", struct{}{}, &cmdRaw); cerr == nil && cmdRaw != "" {
		var cmds []CommandDTO
		if json.Unmarshal([]byte(cmdRaw), &cmds) == nil && len(cmds) > 0 {
			cmdOK = true
			e.commands = make(map[string]*commandRPCClient, len(cmds))
			for _, cd := range cmds {
				name := cd.Name
				e.commands[name] = &commandRPCClient{br: b, path: path, role: role, name: name, def: cd, timeoutMs: cd.TimeoutMs}
			}
		}
	}
	if !protoOK && !cmdOK {
		killFn()
		// 带上插件自己的 stderr:插件在握手前就退出时,go-plugin 只会说
		// "Failed to read any lines from plugin's stdout",真正的原因在它 stderr 里。
		return nil, idleOr(decorateStderr(fmt.Errorf("host-bridge: 插件未按桥协议暴露工具或命令 %s", path), se), se)
	}
	return e, nil
}

// registerAll 注册全部工具+命令并返回聚合注销。
// 命令经 ctx.commands Register(同名冲突显式记警告并跳过该命令,插件继续加载——
// 对齐工具同名策略);ctx.commands 未装配时命令不注册,工具不受影响。
func (b *Bridge) registerAll(e *extEntry) sdk.Disposer {
	disposers := make([]sdk.Disposer, 0, len(e.tools)+len(e.commands))
	for _, t := range e.tools {
		disposers = append(disposers, b.tools.Register(t))
	}
	for _, cmd := range e.commands {
		if b.cmds == nil {
			continue
		}
		d, err := b.cmds.Register(cmd.spec())
		if err != nil {
			b.logErr("host-bridge: 外部命令注册冲突(跳过该命令)", "name", cmd.name, "err", err)
			continue
		}
		disposers = append(disposers, d)
	}
	return func() {
		for _, d := range disposers {
			d()
		}
	}
}
