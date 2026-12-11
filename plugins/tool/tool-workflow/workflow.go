// Package toolworkflow 提供 tool-workflow 插件:workflow 工具(PTC 程序化工具调用)。
// 模型写一段受限 starlark 程序一把过组合多步工具调用(对齐 dsc PTC/DSH tool-workflow):
//   - 脚本内每个可用工具以同名函数暴露(shell{...});无标准库/系统调用 → 天然沙箱;
//   - 结果约定:顶层变量 result 即结果(可赋值 dict/list);
//   - background: true 异步执行,结果经 workflow_collect 取回。
//
// 职责边界(M6.2 拆分):本插件只做 starlark 沙箱执行 + 工具适配;
// 子代理编排(agent/parallel/pipeline)的宿主服务在 host-fanout(ctx.fanout)。
package toolworkflow

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// Plugin 实现 tool-workflow。requires ctx.tools。
type Plugin struct{}

func (p *Plugin) Name() string { return "tool-workflow" }

// Start 注册 workflow 与 workflow_collect 工具。
func (p *Plugin) Start(c sdk.Ctx, _ *sdk.Manifest) (sdk.Disposer, error) {
	var tools sdk.ToolRegistry
	if err := c.Inject("ctx.tools", &tools); err != nil {
		return nil, err
	}
	w := &WorkflowTool{tools: tools, logger: c.Logger(), c: c}
	// 后台任务经 ctx.jobs(host-jobs,M6.1);未装配时 background 调用显式报错
	_ = c.Inject("ctx.jobs", &w.jobsSvc)
	// 子代理编排(M6.2)经 ctx.fanout(host-fanout);未装配时 agent/parallel/pipeline 显式报错
	_ = c.Inject("ctx.fanout", &w.fanout)
	// 表格能力(P3-3e)经 ctx.sheets(host-docview);未装配时 sheet_read/sheet_write 显式报错,
	// sheet_join/sheet_diff/sheet_group 是纯函数,照常可用。
	_ = c.Inject("ctx.sheets", &w.sheets)
	d1 := tools.Register(w)
	d2 := tools.Register(&Collector{w: w})
	return func() { d1(); d2() }, nil
}

// WorkflowTool 执行 starlark 工作流脚本。
type WorkflowTool struct {
	tools   sdk.ToolRegistry
	logger  *slog.Logger
	jobsSvc sdk.JobService    // 可为 nil:host-jobs 未装配时 background 报错
	sheets  sdk.SheetsService // 可为 nil:host-docview 未装配时 sheet_read/sheet_write 显式报错
	fanout  sdk.FanoutService // 可为 nil:host-fanout 未装配时 agent/parallel/pipeline 报错
	c       sdk.Ctx
}

func (w *WorkflowTool) Definition() sdk.ToolDefinition {
	return sdk.ToolDefinition{
		Name:        "workflow",
		Description: "用受限 starlark 程序一把过组合多步工具调用;每个可用工具以同名函数暴露;顶层变量 result 即结果;background:true 异步。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"script":     map[string]any{"type": "string"},
				"background": map[string]any{"type": "boolean"},
			},
			"required": []any{"script"},
		},
	}
}

func (w *WorkflowTool) Execute(ctx context.Context, raw string) (any, error) {
	var a struct {
		Script     string `json:"script"`
		Background bool   `json:"background,omitempty"`
	}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return nil, fmt.Errorf("workflow: args: %w", err)
	}
	if strings.TrimSpace(a.Script) == "" {
		return nil, fmt.Errorf("workflow: 缺少 script")
	}
	if a.Background {
		// 真异步(M6.1):提交到 ctx.jobs 立即返回,不阻塞回合;结果经 workflow_collect 轮询
		if w.jobsSvc == nil {
			return map[string]any{"error": "后台任务需要 host-jobs 插件(ctx.jobs 未装配)"}, nil
		}
		id, err := w.jobsSvc.Run(func(ctx context.Context) (any, error) {
			return w.run(ctx, a.Script)
		})
		if err != nil {
			return map[string]any{"error": err.Error()}, nil
		}
		return map[string]any{"background": true, "job_id": id}, nil
	}
	result, err := w.run(ctx, a.Script)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	return result, nil
}

// workflowMaxSteps starlark 步数上限(安全审计 C4,2026-09-27):脚本由模型书写,
// `while True: pass` 这类**纯计算死循环**此前没有任何上限 —— 解释器只在工具调用边界看 ctx,
// 于是循环一转,宿主进程就 100% CPU 挂死(所有会话一起卡住)。上限取 10M 步(亚秒级 CPU),
// 正常编排(几十次工具调用 + 轻量循环)远够用;超限由解释器自己 cancel("too many steps")。
const workflowMaxSteps = 10_000_000

// run 解释执行脚本:工具以同名函数暴露,result 变量即结果。
func (w *WorkflowTool) run(ctx context.Context, script string) (any, error) {
	predeclared := starlark.StringDict{}
	for _, t := range w.tools.List() {
		name := t.Name
		if name == "workflow" || name == "workflow_collect" {
			continue // 嵌套/收集禁用
		}
		predeclared[name] = starlark.NewBuiltin("tool_"+name, func(th *starlark.Thread, fn *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			return w.callTool(th, ctx, name, args, kwargs)
		})
	}
	// 子代理编排(M6.2):agent / parallel / pipeline(薄适配 → host-fanout 服务)
	predeclared["agent"] = starlark.NewBuiltin("agent", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		return w.builtinAgent(ctx, args, kwargs)
	})
	predeclared["parallel"] = starlark.NewBuiltin("parallel", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		return w.builtinParallel(ctx, args, kwargs)
	})
	predeclared["pipeline"] = starlark.NewBuiltin("pipeline", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		return w.builtinPipeline(ctx, args, kwargs)
	})

	// 表格函数(P3-3e):读/写走 ctx.sheets,对位/聚合/差集是纯函数。
	w.sheetBuiltins(ctx, predeclared)

	thread := &starlark.Thread{Name: "workflow"}
	thread.Print = func(th *starlark.Thread, msg string) {
		w.logger.Info("workflow print", "msg", msg)
	}
	thread.SetMaxExecutionSteps(workflowMaxSteps)
	thread.OnMaxSteps = func(th *starlark.Thread) {
		th.Cancel(fmt.Sprintf("脚本步数超过上限 %d(疑似死循环或超大循环)", workflowMaxSteps))
	}
	// ctx 取消 → 打断解释器:不这么做的话**纯计算循环**(while True: pass / 巨型列表构造)
	// 永远走不到工具调用边界,ctx.Err() 检查形同不存在 —— 宿主进程被挂死在 100% CPU
	// (整个 harness 一起没响应)。Cancel 可跨 goroutine 调用(starlark-go 有文档保证)。
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			thread.Cancel("已取消: " + ctx.Err().Error())
		case <-stopWatch:
		}
	}()

	globals, err := starlark.ExecFileOptions(scriptOptions(), thread, "workflow.star", script, predeclared)
	if err != nil {
		return nil, err
	}
	if v, ok := globals["result"]; ok {
		return valueToGo(v), nil
	}
	return nil, fmt.Errorf("workflow: 脚本未定义 result 变量")
}

// callTool 脚本内的工具函数:kwargs 即工具字段;单位置字符串按 command 处理。
func (w *WorkflowTool) callTool(th *starlark.Thread, ctx context.Context, name string, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if name == "workflow" || name == "workflow_collect" {
		return nil, fmt.Errorf("workflow: 嵌套调用 %q 被禁用", name)
	}
	obj := kwargMap(kwargs)
	if len(args) == 1 {
		switch v := args[0].(type) {
		case starlark.String:
			obj["command"] = v.GoString()
		default:
			if m, ok := valueToGo(v).(map[string]any); ok {
				mergeInto(obj, m)
			} else {
				obj["value"] = valueToGo(v)
			}
		}
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	res, err := w.tools.Execute(ctx, name, string(b))
	if err != nil {
		return goToValue(map[string]any{"error": err.Error()}), nil
	}
	if res.Error != "" {
		return goToValue(map[string]any{"error": res.Error}), nil
	}
	var out any
	if err := json.Unmarshal([]byte(res.Content), &out); err != nil {
		return starlark.String(res.Content), nil
	}
	return goToValue(out), nil
}

// kwargMap 将 starlark kwargs/单位置 dict 归一为 go map。
func kwargMap(kwargs []starlark.Tuple) map[string]any {
	obj := map[string]any{}
	for _, k := range kwargs {
		obj[k[0].(starlark.String).GoString()] = valueToGo(k[1])
	}
	return obj
}

// —— 子代理编排(M6.2,拆分后薄适配 host-fanout)——

// builtinAgent agent({"input": ...}):单子代理一轮(转调 ctx.fanout.Agent)。
func (w *WorkflowTool) builtinAgent(ctx context.Context, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if w.fanout == nil {
		return goToValue(map[string]any{"error": "子代理编排需要 host-fanout 插件(ctx.fanout 未装配)"}), nil
	}
	obj := kwargMap(kwargs)
	if len(args) == 1 {
		if m, ok := valueToGo(args[0]).(map[string]any); ok {
			mergeInto(obj, m)
		}
	}
	input, _ := obj["input"].(string)
	if strings.TrimSpace(input) == "" {
		return nil, fmt.Errorf("agent: 需要 input 字符串")
	}
	result, err := w.fanout.Agent(ctx, input)
	if err != nil {
		return goToValue(map[string]any{"error": err.Error()}), nil
	}
	return goToValue(map[string]any{"result": result}), nil
}

// builtinParallel parallel({"agents": [...]}):并发扇出多个子代理并聚合(转调 ctx.fanout.Parallel)。
func (w *WorkflowTool) builtinParallel(ctx context.Context, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if w.fanout == nil {
		return goToValue(map[string]any{"error": "子代理编排需要 host-fanout 插件(ctx.fanout 未装配)"}), nil
	}
	obj := kwargMap(kwargs)
	if len(args) == 1 {
		if m, ok := valueToGo(args[0]).(map[string]any); ok {
			mergeInto(obj, m)
		}
	}
	rawAgents, ok := obj["agents"].([]any)
	if !ok || len(rawAgents) == 0 {
		return nil, fmt.Errorf("parallel: 需要非空 agents 列表")
	}
	inputs := make([]string, 0, len(rawAgents))
	for _, a := range rawAgents {
		if m, ok := a.(map[string]any); ok {
			if in, ok := m["input"].(string); ok && strings.TrimSpace(in) != "" {
				inputs = append(inputs, in)
				continue
			}
		}
		return nil, fmt.Errorf(`parallel: agents 每项须为 {"input": 字符串}`)
	}
	results := w.fanout.Parallel(ctx, inputs)
	items := make([]any, 0, len(results))
	for _, r := range results {
		item := map[string]any{"input": r.Input}
		if r.Error != "" {
			item["error"] = r.Error
		} else {
			item["result"] = r.Result
		}
		items = append(items, item)
	}
	return goToValue(map[string]any{"agents": items}), nil
}

// builtinPipeline pipeline({"steps": [...]}):串行链,上一步输出作为下一步输入(转调 ctx.fanout.Pipeline)。
func (w *WorkflowTool) builtinPipeline(ctx context.Context, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if w.fanout == nil {
		return goToValue(map[string]any{"error": "子代理编排需要 host-fanout 插件(ctx.fanout 未装配)"}), nil
	}
	obj := kwargMap(kwargs)
	if len(args) == 1 {
		if m, ok := valueToGo(args[0]).(map[string]any); ok {
			mergeInto(obj, m)
		}
	}
	rawSteps, ok := obj["steps"].([]any)
	if !ok || len(rawSteps) == 0 {
		return nil, fmt.Errorf("pipeline: 需要非空 steps 列表")
	}
	steps := make([]string, 0, len(rawSteps))
	for _, s := range rawSteps {
		in, ok := s.(string)
		if !ok || strings.TrimSpace(in) == "" {
			return nil, fmt.Errorf("pipeline: steps 每项须为输入字符串")
		}
		steps = append(steps, in)
	}
	stepsOut, final, err := w.fanout.Pipeline(ctx, steps)
	items := make([]any, 0, len(stepsOut))
	for _, r := range stepsOut {
		item := map[string]any{"input": r.Input}
		if r.Error != "" {
			item["error"] = r.Error
		} else {
			item["result"] = r.Result
		}
		items = append(items, item)
	}
	res := map[string]any{"steps": items, "result": final}
	if err != nil {
		res["error"] = err.Error()
	}
	return goToValue(res), nil
}

// Collector 收集异步结果。
type Collector struct {
	w *WorkflowTool
}

func (c *Collector) Definition() sdk.ToolDefinition {
	return sdk.ToolDefinition{
		Name:        "workflow_collect",
		Description: "取回 background workflow 的结果:{job_id}",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []any{"job_id"},
		},
	}
}

func (c *Collector) Execute(ctx context.Context, raw string) (any, error) {
	var a struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return nil, err
	}
	return CollectResult(ctx, c.w.jobsSvc, a.JobID), nil
}

// —— 值转换(starlark ↔ go) ——

func valueToGo(v starlark.Value) any {
	switch v := v.(type) {
	case starlark.NoneType:
		return nil
	case starlark.Bool:
		return bool(v)
	case starlark.Int:
		if i, ok := v.Int64(); ok {
			return i
		}
		return v.String()
	case starlark.Float:
		return float64(v)
	case starlark.String:
		return v.GoString()
	case starlark.Tuple:
		out := make([]any, 0, len(v))
		for _, e := range v {
			out = append(out, valueToGo(e))
		}
		return out
	case *starlark.List:
		out := make([]any, 0, v.Len())
		for i := 0; i < v.Len(); i++ {
			out = append(out, valueToGo(v.Index(i)))
		}
		return out
	case *starlark.Dict:
		out := map[string]any{}
		for _, k := range v.Keys() {
			if x, found, err := v.Get(k); found && err == nil {
				out[keyOf(k)] = valueToGo(x)
			}
		}
		return out
	default:
		return v.String()
	}
}

func goToValue(x any) starlark.Value {
	switch v := x.(type) {
	case nil:
		return starlark.None
	case bool:
		return starlark.Bool(v)
	case string:
		return starlark.String(v)
	case int:
		return starlark.MakeInt(v)
	case int64:
		return starlark.MakeInt64(v)
	case float64:
		return starlark.Float(v)
	case []any:
		out := make([]starlark.Value, 0, len(v))
		for _, e := range v {
			out = append(out, goToValue(e))
		}
		return starlark.NewList(out)
	case map[string]any:
		d := starlark.NewDict(len(v))
		for k, e := range v {
			d.SetKey(starlark.String(k), goToValue(e))
		}
		return d
	default:
		return starlark.String(fmt.Sprint(v))
	}
}

// keyOf dict 键转字符串(dict 键多为主 starlark.String;用 GoString 取真实内容)。
func keyOf(k starlark.Value) string {
	if s, ok := k.(starlark.String); ok {
		return s.GoString()
	}
	return k.String()
}

func mergeInto(base map[string]any, extra map[string]any) {
	for k, v := range extra {
		base[k] = v
	}
}

// scriptOptions 脚本语法选项(**单一事实源**):执行走 run(),离线校验走 CheckScript,
// 两处必须用同一份 —— 否则会出现「校验说没事、真跑语法错」这种最坏的组合。
var scriptOptions = func() *syntax.FileOptions {
	return &syntax.FileOptions{Set: true, While: true}
}

// CheckScript 静态校验(零副作用):给角色包的 recipes/<名>.star 做导入前/契约测试用。
//
// **必须走 resolve,不能只 parse**:执行链是 `ExecFileOptions`(内部 parse + resolve),
// 而 resolve 阶段才会报出结构错误 —— 顶层 while / 顶层 return / 改写全局变量这些,
// parse 全都放行。只 parse 的闸会给出「校验说没事、真跑报错」这一种最坏的组合
// (2026-12-11 审查实测:顶层 while 的配方 CheckScript 放行,run() 报
// "while loop not within a function")。
//
// 仍**不执行**:resolve 只做名字绑定(不做 I/O),load() 用"恒不存在"的桩拒绝(配方不该 load)。
func CheckScript(script, name string) error {
	if strings.TrimSpace(script) == "" {
		return fmt.Errorf("配方 %s 是空的", name)
	}
	// isPredeclared 恒 true:工具名是**调用期**才装配的(由工具注册表提供),校验时无从知道
	// 有哪些 —— 名字宽松是为了不误报;结构错误(顶层 while/return、改写全局)与名字无关,
	// 那才是这条闸要拦的东西。
	if _, _, err := starlark.SourceProgramOptions(scriptOptions(), name, script, func(string) bool { return true }); err != nil {
		return fmt.Errorf("配方 %s 校验失败: %w", name, err)
	}
	return nil
}
