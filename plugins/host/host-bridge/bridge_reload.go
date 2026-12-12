// 本文件:热重载与监听事件处理(Reload/reloadAll/watch 回调/失联重启)。
package hostbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// Reload 按外部插件名重启进程(实现 sdk.ExternalPlugins;名字 = 外部插件目录名)。
// 与文件监听热重载共用 reload 路径(同一把 reloadMu 串行化)。
// 未加载但目录存在 = 从磁盘补加载(用户刚加的第一个 MCP server 无需重启即可生效)。
func (b *Bridge) Reload(name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("host-bridge: 缺少外部插件名")
	}
	path, err := b.pluginPath(name)
	if err != nil {
		return err
	}
	if b.entryFor(path, roleOf(name, path)) == nil {
		// 未加载:目录里没有(pluginPath 已报错)或上次加载失败/自述空闲;
		// reload 对"不在 entries 里的路径"走 loadOne 补加载分支。
		// 记 INFO 而非 ERROR:用户刚加第一个 MCP server 走的就是这条路,不是故障。
		b.logInfo("host-bridge: 外部插件尚未加载,按补加载处理", "name", name, "path", path)
	}
	rerr := b.reload(path, roleOf(name, path))
	if errors.Is(rerr, errPluginIdle) {
		// 自述空闲(未配置任何 server)不是重启失败:配置已保存,只是没有要加载的东西。
		return nil
	}
	if b.entryFor(path, roleOf(name, path)) == nil {
		return fmt.Errorf("host-bridge: 重启 %s 失败(详见日志;多为进程启动失败或握手拒绝)", name)
	}
	return nil
}

// pluginPath 由外部插件名定位二进制(名字 = 文件基名去平台扩展名,如 "tool-mcp")。
// 两种落点都支持:
//   - 发布布局 plugins/<名>/<名>[.exe](internal/embed.pluginDst 释放);
//   - 扁平布局 plugins/<名>[.exe](测试/手工摆放)。
//
// 不经名称硬编码扩展名 —— Windows 产物是 tool-mcp.exe,目录名仍是 tool-mcp。
func (b *Bridge) pluginPath(name string) (string, error) {
	// 1) 已加载条目优先(任意目录布局都能命中;不必猜落点)
	b.mu.RLock()
	for key, e := range b.entries {
		p := keyPathOf(key, e)
		if externalPluginName(p) == name || (e != nil && e.role == name) {
			// 多角色二进制:名字命中的是**角色**(tool-kit 提供 tool-basic 时,
			// 插件名是 tool-basic 而文件名是 tool-kit)。
			b.mu.RUnlock()
			return p, nil
		}
	}
	b.mu.RUnlock()

	// 2) 未加载:在两种落点里找(目录不存在/为空 = 未安装)
	var cands []string
	if ents, err := os.ReadDir(b.dir); err == nil {
		for _, e := range ents {
			if !e.IsDir() && isExternalPluginBin(e.Name()) && externalPluginName(e.Name()) == name {
				cands = append(cands, filepath.Join(b.dir, e.Name()))
			}
		}
	}
	sub := filepath.Join(b.dir, name)
	if ents, err := os.ReadDir(sub); err == nil {
		for _, e := range ents {
			if !e.IsDir() && isExternalPluginBin(e.Name()) {
				cands = append(cands, filepath.Join(sub, e.Name()))
			}
		}
	}
	switch len(cands) {
	case 0:
		return "", fmt.Errorf("host-bridge: 外部插件 %q 未安装(在 %s 下找不到 %s[.exe] 或 %s/%s)",
			name, b.dir, name, name, name)
	case 1:
		return cands[0], nil
	default:
		sort.Strings(cands)
		return "", fmt.Errorf("host-bridge: 外部插件 %q 有多个候选 %v,请只保留一个", name, cands)
	}
}

// entryKey 条目键 = 路径 + 角色。
//
// 为什么不能只用路径:tool-kit 一个文件提供四个角色,四个条目若共用一个键,后一个会覆盖
// 前一个(工具双注册 / 前一个进程永不回收)。键里带角色后,四个角色可**分别**开关、重载、
// 崩溃拉起 —— 而配置文件里的插件 id 一个都没变。
func entryKey(path, role string) string {
	if role == "" {
		return path
	}
	return path + "#" + role
}

// rolesOf 问一个外部二进制它提供哪些角色(2026-10-02 瘦身)。
//
// 协议:运行 `bin --roles`,成功则 stdout 是一个 JSON 字符串数组。
//
// **向后兼容的关键**:命令失败 / 输出不是 JSON / 数组为空 / 列表里有空项 ⇒
// 返回 `[""]`,意思是「按**合并前**的老方式起一个无参进程」。第三方自己放进
// plugins/ 的外部插件(或任何不认识 --roles 的二进制)完全不受影响。
// 兜底刻意用**空角色**而不是文件基名:空角色让条目键保持等于路径,于是所有按路径
// 寻址的老代码(测试替身、文件监听)一行都不用改;用文件基名当角色会把
// 键变成 `路径#名字`,老代码全部失配(第一版就这么栽的,表现为「条目缺失」)。
// 探测与能力自报(CapsFlag)一样有超时与凭据隔离,不给 GAH_CB_*/GAH_PLUGIN。
func rolesOf(bin string) ([]string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), rolesProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, RolesFlag)
	cmd.Env = sdk.SanitizedEnv(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		// 「非零退出」与「超时」是**两件事**,原来都归一到 legacyRole:
		//
		//	非零退出 = 这个二进制**不支持** --roles(第三方单角色插件的正常情形)—— 结论可靠;
		//	超时     = 我们**没测出来**(机器忙 / 冷页缓存 / shell wrapper 启动慢)—— 结论不可靠。
		//
		// 两者语义相反却被同一个出口归一,后果是:高负载机器上多角色二进制被当成
		// 「单角色」启动 ⇒ 缺角色参数 ⇒ 握手失败 ⇒ **工具整组消失**,而日志里只有
		// 「用法:tool-kit <角色>...」,与真实原因毫无关系。
		//
		// ⚠️ 超时**仍然**降级成 legacyRole(不改这个方向):第三方单角色插件在超时下
		// 恰好会得到**正确**结果(它本来就是无参插件)。若改成「超时就跳过」,那才是
		// 回归 —— 完全正常的第三方插件会在慢机器上集体消失。
		// 要改的是**留痕**(第二个返回值),不是降级方向。
		return legacyRole(), errors.Is(ctx.Err(), context.DeadlineExceeded)
	}
	var roles []string
	if json.Unmarshal(bytes.TrimSpace(out), &roles) != nil || len(roles) == 0 {
		return legacyRole(), false
	}
	for _, r := range roles {
		if strings.TrimSpace(r) == "" {
			return legacyRole(), false // 有空项 = 清单不可信,退回老行为
		}
	}
	return roles, false
}

// legacyRole 「合并前」的单角色标记(空字符串 = 无子命令)。
func legacyRole() []string { return []string{""} }

// RolesFlag 角色自描述标志(与 extplugins/toolkit 的常量同值;
// 这里显式写一份:宿主不该为了一个协议常量去 import 外部工具二进制所在的包)。
const RolesFlag = "--roles"

// externalPluginName 由二进制路径推外部插件名(文件基名去 .exe)。
func externalPluginName(path string) string {
	return strings.TrimSuffix(filepath.Base(path), ".exe")
}

// reload 二进制变更/档位变更:dispose 旧进程并加载新实例(热重载接线)。
// reloadAll 重启全部外部工具进程(工作区切换后:宿主 cwd 已变,新进程继承新 cwd)。
// 逐个 reload(先注销+kill 再 loadOne+注册);失败条目记日志跳过(软降级,同热更新)。
func (b *Bridge) reloadAll() {
	b.mu.RLock()
	pairs := make([][2]string, 0, len(b.entries))
	for key, e := range b.entries {
		p := key
		if e != nil && e.path != "" {
			p = e.path
		}
		pairs = append(pairs, [2]string{p, e.role})
	}
	b.mu.RUnlock()
	for _, pr := range pairs {
		_ = b.reload(pr[0], pr[1])
	}
}

// keyPathOf 取条目键里的路径部分(`路径#角色` → `路径`)。
//
// 为什么需要:条目键现在是「路径+角色」(瘦身),而**按插件名找文件**仍须按文件匹配
// (名字是角色,文件是 tool-kit)。手工构造的条目(单测替身)可能不填 e.path ⇒ 兜底从键里切。
func keyPathOf(key string, e *extEntry) string {
	if e != nil && e.path != "" {
		return e.path
	}
	if i := strings.IndexByte(key, '#'); i > 0 {
		return key[:i]
	}
	return key
}

// roleOf 一个「插件名」对应的角色:多角色二进制里名字就是角色;老式单角色二进制
// 名字 = 文件基名(角色为空 ⇒ 无参起,合并前行为)。
func roleOf(name, path string) string {
	if externalPluginName(path) == name {
		return "" // 文件名就是插件名 ⇒ 老式单角色
	}
	return name
}

// onWatchEvent 监听事件回调:按「文件还在吗」与「是文件还是目录」分流。
//
// 为何要分流(2026-10-03):事件给的是**变化的那个路径**。
//   - 已加载的插件二进制被重编译 → 逐角色重载(旧语义);
//   - **运行中新增**的插件 → reloadLocked 的「未加载分支」会把它装载进来;
//   - **新增目录**(发布布局的 `plugins/<名>/` 整个落盘、`cp -r`、解压包)→
//     目录本身不是插件二进制,拿它去 `rolesOf` 只会探测失败返回空,于是这一整支被静默
//     丢弃,症状是「放了插件但没生效」,日志只有一行探测失败。监听改成递归后事件能收到了,
//     但这一步不补上等于白补。
//   - **文件没了**(删掉二进制 / 删掉整个插件目录)→ **卸载**,不是重载。
//     这一支原先根本不存在:watcher 只报 Write|Create|Rename,Remove 被显式排除
//     (注释说"删除由 plugin-manager 决定"),而外部插件这条路**没有 plugin-manager 介入**
//     ⇒ 用户 `rm` 掉文件,进程继续跑(持工具注册 + 回调 token)直到 gah 重启,
//     「我删了它」给的是**虚假的安全感**。见 internal/watch 的去抖与存在性判定。
func (b *Bridge) onWatchEvent(path string) {
	if strings.TrimSpace(path) == "" {
		return // 监听错误上报(watcher 侧已记日志),此处不做事
	}
	// 先判存在性:watcher 侧已经去抖 + 判过,这里再判一次是为了覆盖「同一次落盘里
	// 先 Create 后 Remove」的顺序(文件已不存在 ⇒ 就是一次删除)。
	if _, err := os.Lstat(path); err != nil {
		b.onPathRemoved(path)
		return
	}
	if fi, err := os.Stat(path); err == nil && fi.IsDir() {
		b.loadUnder(path)
		return
	}
	// 一个二进制可能是多角色(瘦身):逐角色重载,只重载**当时已加载**的那些
	// (未加载的新文件走 loadedRolesOf 的 rolesOf 兜底 → 由 reloadLocked 装载)。
	for _, role := range b.loadedRolesOf(path) {
		_ = b.reload(path, role)
	}
}

// onPathRemoved 某个路径没了 ⇒ 卸载它下面**已加载**的条目(停进程 + 撤工具注册)。
//
// 为什么只按「已加载的」:路径没了之后没有任何办法知道它提供过哪些角色,而逐角色
// 询问一个不存在的二进制只会拿到失败。那些没加载的条目本来就不占资源,不需要处理。
func (b *Bridge) onPathRemoved(path string) {
	// 目录被删:里面的二进制路径也一并算没了(watcher 会逐个报文件事件,这里先兜底)。
	for _, e := range b.entriesAtOrUnder(path) {
		if n := b.unloadPath(e); n > 0 {
			b.logInfo("host-bridge: 外部插件二进制已删除,已停掉其进程并撤销工具注册",
				"path", e, "entries", n)
		}
	}
}

// entriesAtOrUnder 找出「路径 == p」或「路径在 p 之下」的已加载条目路径。
func (b *Bridge) entriesAtOrUnder(p string) []string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []string
	seen := map[string]bool{}
	for _, e := range b.entries {
		if e == nil || e.path == "" {
			continue
		}
		ep, err := filepath.Abs(e.path)
		if err != nil {
			ep = filepath.Clean(e.path)
		}
		if ep != abs && !strings.HasPrefix(ep, abs+string(filepath.Separator)) {
			continue
		}
		if !seen[ep] {
			seen[ep] = true
			out = append(out, ep)
		}
	}
	sort.Strings(out)
	return out
}

// loadUnder 装载某个目录下的全部外部插件(新增目录布局用;已加载的会被 reload)。
func (b *Bridge) loadUnder(dir string) {
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !isExternalPluginBin(d.Name()) {
			return nil // 读不到这一项就跳过,不影响其余
		}
		for _, role := range b.loadedRolesOf(path) {
			_ = b.reload(path, role)
		}
		return nil
	})
}

// loadedRolesOf 某个二进制**当前已加载**的角色(文件监听按它逐个重载)。
func (b *Bridge) loadedRolesOf(path string) []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []string
	for _, e := range b.entries {
		if e != nil && e.path == path {
			out = append(out, e.role)
		}
	}
	if len(out) == 0 {
		// 没加载过(刚放进来的文件):按 rolesOf 问一次。
		//
		// 这里**丢掉 uncertain**:热重载路径只取角色列表去重载,而重载走的是
		// reloadLocked → loadOne,那里另有一次 caps 探测与真实的握手超时(30s)。
		// 留痕由 loadEntries 那条路径负责(只有它在 boot 时批量决定"装不装")。
		roles, _ := rolesOf(path)
		return roles
	}
	return out
}

func (b *Bridge) reload(path, role string) error {
	b.reloadMu.Lock()
	defer b.reloadMu.Unlock()
	return b.reloadLocked(path, role)
}

// reloadLocked 同 reload,但要求调用方**已持** reloadMu。
func (b *Bridge) reloadLocked(path, role string) error {
	mode, root := b.sandboxModeRoot()
	return b.reloadLockedTier(path, role, mode, root)
}

// reloadLockedTier 按显式档位/根重建条目。
//
// 分桶后重建是**整件插件**的事:注册只做一次(与档无关的代理),进程实例按沙箱上下文分桶。
// 重建 = 撤注册 + 停掉**全部**桶的实例 + 按当前档重新加载一个实例 + 重新注册
// (工具定义可能随二进制/配置变化,必须重新枚举 —— 与分桶前的语义一致)。
// 只关"当前档那个实例"会留下别的桶拿着**旧二进制**继续跑,那比不重建更坑。
func (b *Bridge) reloadLockedTier(path, role, mode, root string) error {
	key := entryKey(path, role)
	b.mu.Lock()
	entry, ok := b.entries[key]
	b.mu.Unlock()
	if !ok {
		if isExternalPluginBin(filepath.Base(path)) {
			e, err := b.loadOneTier(path, role, mode, root)
			switch {
			case err == nil:
				unreg := b.registerAll(e)
				b.mu.Lock()
				e.unreg = unreg
				e.path = path
				b.entries[key] = e
				b.mu.Unlock()
			case errors.Is(err, errPluginIdle):
				// 自述空闲(如 tool-mcp 未配置 server):没用到这个功能,不是故障。
				b.logInfo("host-bridge: 外部插件未参与(自述空闲)", "path", path, "reason", err)
				return errPluginIdle
			default:
				b.logErr("host-bridge: 热重载加载新插件失败", "path", path, "err", err)
				return err
			}
		}
		return nil
	}
	// 先摘实例再关:重建窗口内的调用拿到"未加载"(而不是一个已死的 client),
	// 并且不会在旧条目上再新起桶(见 spawnBucket 的条目同一性检查)。
	entry.unreg()
	old := func() []*pluginInstance {
		b.mu.Lock()
		defer b.mu.Unlock()
		return entry.drainInstancesLocked()
	}()
	for _, inst := range old {
		inst.kill()
	}
	e, err := b.loadOneTier(path, role, mode, root)
	if err != nil {
		b.mu.Lock()
		delete(b.entries, key)
		b.mu.Unlock()
		if errors.Is(err, errPluginIdle) {
			// 配置被清空等 ⇒ 插件自述空闲:旧条目已正常撤销,只是不再参与(不是失败)。
			b.logInfo("host-bridge: 外部插件未参与(自述空闲)", "path", path, "reason", err)
			return errPluginIdle
		}
		b.logErr("host-bridge: 热重载更新失败,条目已撤销", "path", path, "err", err)
		return err
	}
	unreg := b.registerAll(e)
	b.mu.Lock()
	e.unreg = unreg
	e.path = path
	b.entries[key] = e
	b.mu.Unlock()
	return nil
}

// closeAll 关闭全部插件条目:先摘条目与实例(短锁),再锁外 unreg/kill——
// kill 是优雅等待(每实例最长 2s),持 b.mu 会让所有调用阻塞。
func (b *Bridge) closeAll() {
	b.mu.Lock()
	b.closed = true
	ents := make([]*extEntry, 0, len(b.entries))
	insts := make([][]*pluginInstance, 0, len(b.entries))
	for p, e := range b.entries {
		ents = append(ents, e)
		insts = append(insts, e.drainInstancesLocked())
		delete(b.entries, p)
	}
	b.mu.Unlock()
	for i, e := range ents {
		e.unreg() // 每件插件只注册过一次 ⇒ 只撤销一次
		for _, inst := range insts[i] {
			inst.kill()
		}
	}
}

// entryFor 取条目(未加载/重载中返回 nil)。
func (b *Bridge) entryFor(path, role string) *extEntry {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.entries[entryKey(path, role)]
}

// onDead 某**实例**连接错误 → 标记并异步重建该档实例(60s 节流,防崩溃循环)。
//
// 为何要带实例:分桶后同一个 (路径,角色) 可能有多个进程,只知道 path/role 就会
// 把"别的档那个活着"的实例当成死了的,或者把重生写回错的桶。
func (b *Bridge) onDead(path, role string, inst *pluginInstance) {
	if inst == nil {
		return
	}
	b.mu.Lock()
	if b.closed || !time.Now().After(inst.respawnAt) {
		b.mu.Unlock()
		return
	}
	inst.respawnAt = time.Now().Add(60 * time.Second)
	mode, root := inst.mode, inst.root
	b.mu.Unlock()
	go b.respawn(path, role, mode, root)
}

// respawn 按**同一个档位桶**重建实例(崩溃拉起)。
//
// 刻意不重注册:注册表里是与档无关的代理,实例只是它背后的进程。分桶前那套
// "old.unreg() + registerAll(e)" 在多桶下会变成"重生一个桶顺手多注册一次" —— 同名
// 注册非静默(记警告并跳过)⇒ 表现为工具莫名少一半。
func (b *Bridge) respawn(path, role, mode, root string) {
	n, err := b.loadOneTier(path, role, mode, root)
	if err != nil {
		b.logErr("host-bridge: 崩溃自动拉起失败(60s 节流内不再尝试)", "path", path, "mode", sbDesc(mode), "err", err)
		return
	}
	inst := n.insts[tierKey(mode, root)]
	if inst == nil {
		return
	}
	b.mu.Lock()
	e := b.entries[entryKey(path, role)]
	if b.closed || e == nil { // 卸载与重建撞车:不留"复活"的进程
		b.mu.Unlock()
		inst.kill()
		return
	}
	old := e.insts[tierKey(mode, root)]
	e.insts[tierKey(mode, root)] = inst
	b.mu.Unlock()
	if old != nil && old != inst {
		old.kill()
	}
}

// startPlugin 启动外部插件进程,返回 rpc client 与 kill 函数(崩溃隔离:死进程快速失败)。
// 回调通道:宿主地址经 GAH_CB_ADDR 环境变量注入(外部进程 Dial 后请求宿主服务)。
// configEnvFromCaps 按插件自报的 ConfigEnv 声明生成要追加给子进程的"键=值"项。
//
// 值来源 = 宿主**代读**的搜索配置(宿主进程不在内核沙箱里,读得到;插件进程在 macOS 默认档
// 下读不到,见 internal/searchfile 与 sdk/credentialpath.go)。
//
// 校验纪律对齐 validDataWrites:声明来自**被约束方**,只认白名单键(searchfile.KnownEnvKeys),
// 未知名/超量逐项丢弃并记 ERROR(不整体拒绝加载:插件其余功能仍可用)。
