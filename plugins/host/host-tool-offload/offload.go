// Package hosttooloffload 提供 host-tool-offload 插件:工具结果的**数据面/控制面分流**。
//
// 干什么:订阅 tools/post-execute(waterfall),结果超过单条预算时把原文搬进
// sdk.ToolResult.Data,Content 换成「头 + 省略说明 + 尾」(尽量保持 JSON 合法)。
// 模型只吃瘦身版,界面与会话记录留完整原文(Web 的「展开全文」读 Data)。
//
// 为什么是插件而不是 core 里的一个 if:分流改变的是**模型看到什么** —— 那是策略,
// 得能关、能调预算、能按工具豁免(见 data.skip_tools)。关掉即回到"整份进上下文"的
// 旧行为,不需要改一行代码。
//
// 配置(config/bundle-base.yaml 的 data):
//
//	limit: 20000        # 单条工具结果预算(字符);0 = 关闭分流;正数须 >= minLimit
//	skip_tools: [..]    # 豁免工具名(它们自带更精确的预算,例如 file_read 的行区间)
package hosttooloffload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nekoleamo/go-agent-harness/internal/tooloffload"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// defaultLimit 单条工具结果预算(字符)。20000 ≈ 5k token。
//
// 为什么是它:真实会话里常见的"大结果"是构建日志与网页正文(10k~1MB),而正常的
// 工具结果(读几十行、grep 十几条)都在 2k 以下。取 2 万 = 只碰真正会撑爆上下文的
// 那批,不改变绝大多数回合的模型输入。
const defaultLimit = 20000

// minLimit 单条预算下限(字符)。低于它就不再是「给模型瘦身」,而是「把结果切成碎片」:
//
// internal/tooloffload 的 envelope 注释已经写明这个失败模式(模型看到半截 JSON 会去猜它、
// 甚至照着补全),而在这条预算下模型连「这是什么」都读不到 —— 于是它猜出来的东西会被
// 当成事实继续用。上游 Harness² 对同类参数的处理是硬下限(观测截断 < 10k 直接拒绝,
// 理由写的是 "fabricates defects"):同一个坑,同一道闸。
//
// 取 4000(≈1k token):此时说明文字与 JSON 骨架约占 4%,头尾各能分到 1.5k 以上,
// trimJSON 的字段预算(limit*7/10 = 2800)远高于它自己的 256 放弃线。
const minLimit = 4000

// Plugin 实现 host-tool-offload。
type Plugin struct{}

// Name 返回插件 id。
func (p *Plugin) Name() string { return "host-tool-offload" }

// config 分流配置(从 manifest data 解析;缺省即默认值)。
type config struct {
	limit int
	skip  map[string]bool
	// 原文缓存(P2-2a):保留期与单文件上限。0 = 用 internal/tooloffload 的默认值
	// (7 天 / 8 MiB)。这两个数**只影响缓存**,不影响分流预算本身。
	retainDays int
	maxBytes   int
}

// Start 安装 post-execute 分流器。
func (p *Plugin) Start(c sdk.Ctx, m *sdk.Manifest) (sdk.Disposer, error) {
	cfg, err := parseConfig(m)
	if err != nil {
		return nil, err
	}
	if cfg.limit <= 0 {
		// 显式关掉:不订阅(而不是订阅后什么都不做 —— 少一条每工具都跑的空回调)。
		return func() {}, nil
	}
	store := cfg.store()
	lg := c.Logger()
	page := &resultPageTool{store: store, pageLimit: pageSize(cfg.limit)}
	// 取回入口(P2-2a):原文落了盘才谈得上"取回"。
	// 注:ctx.tools 未装配时取回工具注册不上 —— 那时下面不能对模型宣布"可按 id 取回"。
	var tools sdk.ToolRegistry
	havePageTool := false
	regDisposer := sdk.Disposer(func() {})
	if err := c.Inject("ctx.tools", &tools); err == nil {
		regDisposer = tools.Register(page)
		havePageTool = true
	}
	subDisposer := c.Subscribe("tools/post-execute", func(ctx context.Context, ev *sdk.Event) error {
		res, ok := ev.Payload.(*sdk.ToolResult)
		if !ok || res == nil {
			return nil // 别的形态的载荷:不是我们的面(不猜、不改)
		}
		if res.Data != "" {
			return nil // 工具自己已经分好流:尊重它的(它更懂自己的数据)
		}
		// 取回工具自己必须豁免:它的结果就是"一页",再分流等于自引用 ——
		// 页被截断(模型永远拼不齐原文),每次取回还多写一份缓存(越取越多)。
		if name := sdk.ToolNameFrom(ctx); name == resultPageToolName || cfg.skip[name] {
			return nil
		}
		orig := res.Content
		r := tooloffload.Split(orig, cfg.limit)
		if !r.Trimmed {
			return nil
		}
		res.Data = r.Data
		res.Content = r.Visible
		// 原文落盘 → 模型可以按 offload_id 分段取回**当时**那份原文。
		// 超单文件上限则如实说"没缓存",不假装能取回。
		id, err := store.Save(r.Data)
		switch {
		case err == nil && havePageTool:
			res.OffloadID = id
			res.Content = withOffloadNote(orig, r.Visible, id, cfg.limit)
		case err == nil:
			// 落盘成功但本环境没有取回工具:不写 offload_id / page_hint(那会让模型或界面
			// 去调一个不存在的工具),但如实说「原文已另存」与可行的替代取法。
			res.Content = tooloffload.MarkUncached(r.Visible, "原文已另存(本环境未装配取回工具),请用更窄的取用范围重读")
		case errors.Is(err, tooloffload.ErrTooLarge):
			res.Content = tooloffload.MarkUncached(r.Visible, "原文太大,未缓存(请用更窄的取用范围重读)")
		default:
			// 真实写盘错误(ENOSPC / EACCES / 目录被占成文件…):**不静默** ——
			// 内容里如实写"没缓存",日志留一条 warn。否则界面与模型都分不清
			// "没超预算"与"缓存坏了",而调用方只看 err==nil 就会宣布可以取回。
			res.Content = tooloffload.MarkUncached(r.Visible, "缓存写入失败,未落盘(请用更窄的取用范围重读)")
			lg.Warn("tool-offload: 原文落盘失败(本次不可取回)", "err", err, "tool", sdk.ToolNameFrom(ctx))
		}
		return nil
	})
	return func() { subDisposer(); regDisposer() }, nil
}

// maxRetainDays 缓存保留期上限(10 年)。超过它 time.Duration 乘法会溢出成负数,
// 而负值在 store 里等价于"没配" ⇒ 静默回落默认 7 天。
const maxRetainDays = 3650

// store 由配置构造原文缓存(目录固定经数据根派生,只有保留期/上限可配)。
func (c config) store() tooloffload.Store {
	s := tooloffload.Store{MaxBytes: c.maxBytes}
	if c.retainDays > 0 {
		s.Retain = time.Duration(c.retainDays) * 24 * time.Hour
	}
	return s
}

// resultPageToolName 取回工具名(**单一事实源**:注册、hook 豁免、测试都用它)。
const resultPageToolName = "tool_result_page"

// resultPageTool 按 offload_id 分段取回原文(只读;不重跑工具 —— 重跑可能拿到不同的内容)。
type resultPageTool struct {
	store tooloffload.Store
	// pageLimit 单页上限(由分流预算派生,见 pageSize)。
	pageLimit int
}

func (t *resultPageTool) Definition() sdk.ToolDefinition {
	return sdk.ToolDefinition{
		Name: resultPageToolName,
		Description: "按 offload_id 分段取回被省略的工具结果原文(与界面上看到的逐字节一致)。" +
			"offload_id 在被瘦身的结果里(_offloaded.offload_id 或末尾一行)。offset/limit 以字符计,默认 4000。",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []any{"offload_id"},
			"properties": map[string]any{
				"offload_id": map[string]any{"type": "string", "description": "64 位十六进制 id(见结果里的 offload_id)"},
				"offset":     map[string]any{"type": "integer", "description": "起始字符下标(默认 0)"},
				"limit":      map[string]any{"type": "integer", "description": fmt.Sprintf("本页字符数(默认 4000;上限 %d)", t.pageLimit)},
			},
		},
		PathParamsDeclared: true, // offload_id 是缓存标识,不是文件路径
		// 桌面端落点(P7c):会话流行尾的「n」就走这个工具(不走 REST 旁路),
		// 界面与模型同一条路径 —— 已交付(2457302),故 Pending=false。
		Desktop: sdk.DesktopEntry{Capability: "offload-fetch", Kind: sdk.DesktopView, View: "StreamView"},
	}
}

// pageSize 单页上限 = 分流预算的 3/4。
//
// 为什么不取满预算:一页原样返回时外面还套着 JSON({content, offset, more, next_offset}),
// 换行还要转义 —— 取满预算实测普遍 > limit,于是又被判超预算、再次落盘并换掉 offload_id,
// 模型拿到的"一页"永远缺尾巴(2026-12-12 审查实测)。留 1/4 给封装与转义。
func pageSize(limit int) int {
	n := limit * 3 / 4
	if n < 1000 {
		n = 1000 // 生产上 limit >= minLimit(4000);这条只防御零值构造
	}
	return n
}

func (t *resultPageTool) Execute(_ context.Context, args string) (any, error) {
	var a struct {
		ID     string `json:"offload_id"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal([]byte(args), &a); err != nil {
		return nil, fmt.Errorf("tool_result_page: args: %w", err)
	}
	if strings.TrimSpace(a.ID) == "" {
		return nil, fmt.Errorf("tool_result_page: 缺 offload_id(在被瘦身的结果里找 _offloaded.offload_id)")
	}
	if a.Limit > t.pageLimit {
		a.Limit = t.pageLimit
	}
	page, err := t.store.Page(a.ID, a.Offset, a.Limit)
	if err != nil {
		// 取不到(超期清理/形态非法)给可操作回执,不当硬错误
		return map[string]any{"error": err.Error()}, nil
	}
	return page, nil
}

// parseConfig 读 manifest data。类型写错**显式报错**:预算写错会让分流彻底不生效,
// 而"分流没生效"在界面上看不出来(只会觉得上下文又炸了)。
func parseConfig(m *sdk.Manifest) (config, error) {
	cfg := config{limit: defaultLimit, skip: map[string]bool{}}
	if m == nil || m.Data == nil {
		return cfg, nil
	}
	if v, ok := m.Data["limit"]; ok {
		n, ok := toInt(v)
		if !ok {
			return cfg, fmt.Errorf("host-tool-offload: data.limit 必须是整数(0 = 关闭), got %T", v)
		}
		cfg.limit = n
	}
	// 显式失败而不是静默抬到下限:静默改用户设的数同样属于「静默改意图」,
	// 而 0 已经是「关闭」的合法写法 —— 报错文案把两条合法选择直接写出来。
	if cfg.limit > 0 && cfg.limit < minLimit {
		return cfg, fmt.Errorf(
			"host-tool-offload: data.limit=%d 太小,会把工具结果切成碎片(模型会去猜被省略的部分);"+
				"改成 0(关闭分流)或 >= %d", cfg.limit, minLimit)
	}
	if v, ok := m.Data["skip_tools"]; ok {
		list, ok := v.([]any)
		if !ok {
			return cfg, fmt.Errorf("host-tool-offload: data.skip_tools 必须是字符串列表, got %T", v)
		}
		for _, it := range list {
			name, ok := it.(string)
			if !ok {
				return cfg, fmt.Errorf("host-tool-offload: data.skip_tools 含非字符串项 %T", it)
			}
			cfg.skip[name] = true
		}
	}
	if v, ok := m.Data["cache_retain_days"]; ok {
		n, ok := toInt(v)
		if !ok || n < 0 {
			return cfg, fmt.Errorf("host-tool-offload: data.cache_retain_days 必须是非负整数(0 = 默认 7 天), got %T", v)
		}
		// 上限定 10 年:再大就会让 time.Duration 乘法溢出变成负数,
		// 而 Retain <= 0 会被当成"没配"静默回落 7 天 —— 用户设的数被悄悄换掉。
		if n > maxRetainDays {
			return cfg, fmt.Errorf("host-tool-offload: data.cache_retain_days=%d 太大(上限定 %d 天)", n, maxRetainDays)
		}
		cfg.retainDays = n
	}
	if v, ok := m.Data["cache_max_bytes"]; ok {
		n, ok := toInt(v)
		if !ok || n < 0 {
			return cfg, fmt.Errorf("host-tool-offload: data.cache_max_bytes 必须是非负整数(0 = 默认 8 MiB), got %T", v)
		}
		cfg.maxBytes = n
	}
	return cfg, nil
}

// toInt YAML/JSON 数字在配置层可能是 int / float64 / int64。
func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), float64(int(n)) == n
	}
	return 0, false
}

// withOffloadNote 把 offload_id 注记进瘦身内容,并**保证注记后仍不超预算**。
//
// 为什么不是"注记完就算":预算是硬上限(它决定下一轮请求的大小),注记那几十个字符
// 也是字符。做法是按超出量把预算缩回去重裁一次 —— 注记长度固定,两轮内必收敛。
func withOffloadNote(orig, visible, id string, limit int) string {
	annotated := tooloffload.Annotate(visible, id)
	for i := 0; i < 2; i++ {
		over := len([]rune(annotated)) - limit
		if over <= 0 {
			return annotated
		}
		budget := limit - over - 16 // 再留一点余量(JSON 序列化会让字段值长度与字符数不完全等长)
		if budget < 1000 {
			return annotated // 缩不动了:预算被注记吃掉大半时宁可略超,也不把结果切成碎片
		}
		r := tooloffload.Split(orig, budget)
		if !r.Trimmed {
			return annotated
		}
		annotated = tooloffload.Annotate(r.Visible, id)
	}
	return annotated
}
