// 本文件:执行环境(配置代读/env 透传)与进程启动、stderr 环、错误归类。
package hostbridge

import (
	"bytes"
	"errors"
	"fmt"
	"net/rpc"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/nekoleamo/go-agent-harness/internal/searchfile"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// 优先级:宿主 env 里经 GAH_EXT_ENV_PASS 点名且**有值**的键不注入(显式点名优先于按文件注入,
// 与 tool-web 自身的 env > 文件 口径一致);点名了但值为空 / 未点名 → 用文件值。
func (b *Bridge) configEnvFromCaps(caps Capabilities, capsKnown bool) []string {
	if !capsKnown || len(caps.ConfigEnv) == 0 {
		return nil
	}
	allowed := map[string]bool{}
	for _, k := range searchfile.KnownEnvKeys() {
		allowed[k] = true
	}
	// 显式点名的键 → 其值(空值视为"没给",让文件值顶上)。
	passed := map[string]string{}
	for _, kv := range externalEnvPass() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			passed[k] = v
		}
	}
	const maxItems = 16
	var out []string
	cfg, err := searchfile.Load()
	if err != nil {
		// 读不到/坏文件:不注入即可(插件仍可自读文件或另给 env),但要让用户看得见。
		b.logErr("host-bridge: 读取搜索配置失败,跳过配置注入", "path", searchfile.Path(), "err", err)
		return nil
	}
	values := searchfile.EnvValues(cfg)
	for i, rawKey := range caps.ConfigEnv {
		if i >= maxItems {
			b.logErr("host-bridge: 插件自报配置项过多,超出部分已忽略", "max", maxItems)
			break
		}
		key := strings.TrimSpace(rawKey)
		switch {
		case key == "":
			continue // 空项静默跳过(不制造噪音)
		case !allowed[key]:
			b.logErr("host-bridge: 插件自报的配置项不在白名单,已忽略", "key", rawKey, "allowed", searchfile.KnownEnvKeys())
			continue
		case passed[key] != "":
			continue // 宿主 env 显式点名且有值:不覆盖
		}
		if v := values[key]; v != "" {
			out = append(out, key+"="+v)
		}
	}
	return out
}

// externalEnvPass 显式放行的宿主 env 键(GAH_EXT_ENV_PASS,逗号分隔;键名大小写敏感,
// 与 os.LookupEnv 语义一致,写错大小写即静默不放行):
// 凭据默认不下传外部插件;个别外部插件确需某凭据时(如 EXA_API_KEY 经 env 而非配置文件),
// 由用户在 gah-data/env.sh 里点名放行——放行即视为用户明确把该凭据交给外部进程。
func externalEnvPass() []string {
	raw, ok := os.LookupEnv("GAH_EXT_ENV_PASS")
	if !ok || strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if v, ok := os.LookupEnv(name); ok {
			out = append(out, name+"="+v)
		}
	}
	return out
}

func startPlugin(argv []string, cbAddr, cbToken string, extraEnv, configEnv []string) (*rpc.Client, func(), *pluginStderr, error) {
	// argv[0] = 插件本体(可能已被内核沙箱包装器包着,见 pluginsandbox.go)。
	bin := argv[0]
	cmd := exec.Command(bin, argv[1:]...)
	// 凭据隔离:外部插件进程不继承宿主凭据(滤除 *_API_KEY/*_TOKEN/AWS_* 等;GAH_* 宿主配置与
	// PATH/HOME 等基础键保留),回调通道凭据 GAH_CB_* 仅注入给插件本体,由 sdk.SanitizedEnv 拦在下游。
	// 确需凭据的插件由用户在 gah-data/env.sh 里经 GAH_EXT_ENV_PASS 显式点名放行。
	// 握手键 GAH_PLUGIN 由传输层(startPluginRPC)追加 —— 与旧版 go-plugin 的 magic cookie
	// 等价,且**不**会把整份宿主环境再 append 一遍(旧版 SkipHostEnv 栏掉的正是这个洞)。
	cmd.Env = sdk.SanitizedEnv(os.Environ())
	cmd.Env = append(cmd.Env, "GAH_CB_ADDR="+cbAddr, "GAH_CB_TOKEN="+cbToken)
	cmd.Env = append(cmd.Env, externalEnvPass()...)
	// 配置注入(第八十五批):按插件自报的 ConfigEnv 从宿主配置文件代读的值(不经宿主源 env,
	// 所以不受上一条凭据过滤影响)。优先级在 configEnvFromCaps 里定死:显式点名且有值 > 文件。
	cmd.Env = append(cmd.Env, configEnv...)
	// 沙箱上下文(有效档位/工作根):插件进程自己拿不到 ctx.sandbox,而它内部要起的子进程
	// (MCP server、子命令)需要这个信息才能施加内核沙箱(见 internal/kernelsandbox)。
	cmd.Env = append(cmd.Env, extraEnv...)
	cmd.SysProcAttr = pluginProcAttr() // 独立进程组:退出时可连插件派生的子进程一并回收
	// 插件子进程的 stderr 接到环形缓冲上(旧版 go-plugin 默认丢进 io.Discard,插件自己说的
	// 原因——缺配置/端口占用/权限——全部丢失)。成功时不影响任何输出,失败时拼进错误上报。
	se := &pluginStderr{}
	client, err := startPluginRPC(cmd, se)
	if err != nil {
		return nil, nil, se, idleOr(decorateStderr(fmt.Errorf("host-bridge: 启动外部插件失败 %s", bin), se), se)
	}
	return client, func() {
		client.Close()       // 关读写端 → 插件侧 stdin EOF → ServeRPC 自行退出
		killPluginGroup(cmd) // 组杀残余后代(MCP server 等)与未退出的插件本体
	}, se, nil
}

// pluginStderrLines / pluginStderrBytes 保留插件 stderr 的尾部上限(行数 + 字符数)。
const (
	pluginStderrLines = 8
	pluginStderrBytes = 600
)

// pluginStderr 捕获外部插件子进程 stderr 的尾部(go-plugin 默认丢弃它)。
// 插件在 go-plugin 握手之前退出时,宿主只能看到「Failed to read any lines from
// plugin's stdout」这类谜语 —— 而原因(缺配置/端口占用/权限)正是它写在 stderr 的第一行。
// 并发写自查(go-plugin 单 goroutine 转写,仍然加锁以防未来变动)。
// 桌面版没有终端,这是插件类故障唯一的现场。
type pluginStderr struct {
	mu    sync.Mutex
	lines []string
	part  []byte // 未收行的残留(xattr:插件可能不换行就退出)
}

func (p *pluginStderr) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.part = append(p.part, b...)
	for {
		i := bytes.IndexByte(p.part, '\n')
		if i < 0 {
			break
		}
		p.push(string(p.part[:i]))
		p.part = p.part[i+1:]
	}
	if len(p.part) > pluginStderrBytes { // 超长不换行的输出不能无限涨
		p.push(string(p.part))
		p.part = nil
	}
	return len(b), nil
}

// push 只保留最近 pluginStderrLines 行(调用方持锁)。
func (p *pluginStderr) push(line string) {
	line = strings.TrimRight(line, "\r")
	if strings.TrimSpace(line) == "" {
		return
	}
	p.lines = append(p.lines, line)
	if len(p.lines) > pluginStderrLines {
		p.lines = p.lines[len(p.lines)-pluginStderrLines:]
	}
}

// tail 返回可拼进错误的尾部文本(含尚未换行的残留),超长则截断。
func (p *pluginStderr) tail() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	lines := p.lines
	if s := strings.TrimSpace(string(p.part)); s != "" {
		lines = append(append([]string{}, lines...), s)
	}
	out := strings.Join(lines, " | ")
	if len(out) > pluginStderrBytes {
		out = "…" + out[len(out)-pluginStderrBytes:]
	}
	return out
}

// errPluginIdle 插件自述「本轮不参与」(未配置后端等)。不是故障:boot 不该为它记 ERROR。
var errPluginIdle = errors.New("外部插件未参与本次加载(自述空闲)")

// idleOr 插件 stderr 里出现 IdleMarker ⇒ 归类为 errPluginIdle(拿掉 go-plugin 那层谜语),
// 否则原样返回。调用方用 errors.Is 分流:空闲记 INFO,失败记 ERROR。
func idleOr(err error, se *pluginStderr) error {
	if se == nil {
		return err
	}
	t := se.tail()
	i := strings.Index(t, IdleMarker)
	if i < 0 {
		return err
	}
	reason := strings.TrimSpace(t[i+len(IdleMarker):])
	if j := strings.Index(reason, " | "); j >= 0 { // tail 用 " | " 连接多行:只取标记那一行
		reason = reason[:j]
	}
	return fmt.Errorf("%w: %s", errPluginIdle, reason)
}

// decorateStderr 把插件自身 stderr 的尾部拼进宿主错误;没有输出则原样返回。
func decorateStderr(err error, se *pluginStderr) error {
	if se == nil {
		return err
	}
	t := se.tail()
	if t == "" {
		return err
	}
	return fmt.Errorf("%w;插件自身输出: %s", err, t)
}
