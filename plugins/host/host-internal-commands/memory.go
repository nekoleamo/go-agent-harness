package hostintcmd

// 跨会话记忆的命令面(第一百零九批):`/memory`。
//
// 形态与技能/角色包命令不同:**子命令 + 自由文本**(记忆正文是自然语言,不是标识符),
// 所以走 `/memory add <内容>` 这种"第一段是子命令、后面全是正文"的分派。
//
// 纪律:
//   - 写入只由**人**发起(自动提取是 M2,且必须先有候选 + 批量确认 + 限流);
//   - 每条可 `rm` 删,`rm --from <会话>` 按来源整段删;
//   - `off` 一键关闭注入(偏好位 memory_off,跨端共享)。
//   - 候选池(第一百一十三批):`propose` 提、`candidates` 看、`accept`/`accept-all` 转正、
//     `reject`/`reject-all` 丢弃。**候选不进上下文**,限流在写入口显式报错。

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/nekoleamo/go-agent-harness/internal/memory"
	"github.com/nekoleamo/go-agent-harness/internal/memostore"
	"github.com/nekoleamo/go-agent-harness/internal/prefs"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// cmdMemory /memory list|add|rm|on|off|project [内容]
func (h *Host) cmdMemory(args []string) (string, error) {
	var ms sdk.MemoryService
	if err := h.c.Inject("ctx.memory", &ms); err != nil {
		return "", errString("记忆功能未装配(该构建没装 host-memory 插件)")
	}
	if len(args) == 0 {
		return h.memoryStatus(ms)
	}
	sub := strings.TrimSpace(args[0])
	rest := strings.TrimSpace(strings.Join(args[1:], " "))
	switch sub {
	case "extract":
		return h.memoryExtract(ms, rest)
	case "prune":
		return h.memoryPrune(rest)
	case "history":
		return h.memoryHistory(rest)
	case "import":
		return h.memoryImport(rest)
	case "export":
		return h.memoryExport(rest)
	case "status":
		// 显式 status 子命令:没有它的话 `/memory status` 会掉到 default 分支,被当成
		// 「用户要记的内容」写进记忆 —— 一个看起来成功、实际记了句 "status" 的静默失效。
		return h.memoryStatus(ms)
	case "list":
		return h.memoryListFiltered(ms, args[1:])
	case "candidates":
		return h.memoryCandidates(ms)
	case "propose":
		if rest == "" {
			return "", errString("用法:/memory propose <内容>(先进候选池,确认后才进上下文)")
		}
		cs, err := h.memoryCandidates2(ms)
		if err != nil {
			return "", err
		}
		if err := cs.Propose(rest, ""); err != nil {
			return "", errString(err.Error())
		}
		// 回执先说清「还没生效」再列候选:用户刚提一条时最想知道的是这条**进没进上下文**,
		// 而不是一屏编号(只列编号的话,提完与没提看起来一样)。
		return "已放进候选池(**还没进上下文**;确认之后才生效)。\n" +
			mustMemoryCandidates(h, cs), nil
	case "accept", "reject":
		return h.memoryAcceptReject(ms, sub, args[1:], rest)
	case "accept-all":
		cs, err := h.memoryCandidates2(ms)
		if err != nil {
			return "", err
		}
		n, err := cs.AcceptAllCandidates()
		if err != nil {
			return "", errString(fmt.Sprintf("已转正 %d 条后出错(半截状态,如上):%s", n, err))
		}
		if n == 0 {
			return "候选池是空的,没东西可转正", nil
		}
		return fmt.Sprintf("已转正 %d 条候选为记忆(之后每轮都会带进上下文)", n), nil
	case "reject-all":
		cs, err := h.memoryCandidates2(ms)
		if err != nil {
			return "", err
		}
		n, err := cs.RejectAllCandidates()
		if err != nil {
			return "", errString("驳回失败:" + err.Error())
		}
		return fmt.Sprintf("已丢弃 %d 条候选(没有进记忆)", n), nil
	case "add":
		if rest == "" {
			return "", errString("用法:/memory add [--project] <要记住的内容>(一句话即可,写清「是什么、为什么」)")
		}
		// 项目级写入(P2):`--project` 前缀是必需的分流 —— 不加就是用户级(全局生效),
		// 两者的作用域不同,不能靠猜。
		if strings.HasPrefix(rest, "--project") {
			content := strings.TrimSpace(strings.TrimPrefix(rest, "--project"))
			if content == "" {
				return "", errString("用法:/memory add --project <内容>(只在本项目生效)")
			}
			pa, ok := ms.(projectAdder)
			if !ok {
				return "", errString("该构建不支持项目级写入(ctx.memory 未实现 AddProject)")
			}
			if err := pa.AddProject(content, ""); err != nil {
				return "", errString("记不下来:" + err.Error())
			}
			return "已记住(本项目):" + content, nil
		}
		if err := ms.Add(rest, ""); err != nil {
			return "", errString("记不下来:" + err.Error())
		}
		return "已记住(之后每轮都会带进上下文,最多 " + itoa(ms.Budget()) + " 字节):" + rest, nil
	case "rm":
		return h.memoryRemove(ms, args[1:], rest)
	case "on":
		return "记忆注入:" + onoff(ms.SetEnabled(true)), nil
	case "off":
		return "记忆注入:" + onoff(ms.SetEnabled(false)), nil
	case "scope":
		return h.memoryScope(ms, rest)
	case "probe":
		return h.memoryProbe(ms, rest)
	case "project":
		// 项目级:展示 + 写入入口(add --project)。项目级**自动提取**仍属未做项
		// (提取器统一写用户级;按项目分流需要先给 TurnDigest 带 projectKey)。
		lines := h.memoryProjectLines(ms)
		scopeLine := ""
		if ps, ok := ms.(sdk.MemoryProjectScope); ok {
			if cur, err := ps.ProjectScope(); err == nil && cur != "" {
				scopeLine = "\n  收录范围:" + cur
			}
		}
		if len(lines) == 0 {
			return "本项目还没有项目级记忆。用 /memory add --project <内容> 记一条;用户级用 /memory list 看" +
				scopeLine, nil
		}
		return "本项目记忆:" + scopeLine + "\n  " + strings.Join(lines, "\n  "), nil
	default:
		// 不是已知子命令 ⇒ 当成「用户直接说了要记的内容」(最自然的用法:
		// `/memory 周报里先写结论`,不必先打 add)。
		// 注意不能在这里回落到 memoryStatus:rest 为空恰恰是**只给了一句内容**的
		// 常态,回落会让最自然的用法静默失效(用户以为记住了,其实只看到一段状态)。
		content := strings.TrimSpace(sub + " " + rest)
		if content == "" {
			return h.memoryStatus(ms)
		}
		if err := ms.Add(content, ""); err != nil {
			return "", errString("记不下来:" + err.Error())
		}
		return "已记住:" + content, nil
	}
}

// failTriggerStatusLine status 里的失败触发行(未实现窄接口的构建不显示)。
//
// 单独一行而不是并进提取账:它是**纯规则**路径,零模型成本;与"花了多少钱"混在
// 一起会让人以为触发失败也要花钱。
func failTriggerStatusLine(ms sdk.MemoryService) string {
	ft, ok := ms.(sdk.MemoryFailTrigger)
	if !ok {
		return ""
	}
	hits, fired := ft.FailureTriggerStats()
	if hits == 0 {
		return ""
	}
	return fmt.Sprintf("\n  失败触发(纯规则,零模型调用):累计 %d 次工具失败,已提 %d 条 pitfall 候选(等人工确认)", hits, fired)
}

// ledgerStatusLine status 里的**累计**成本口径(未实现窄接口的构建不显示)。
//
// 为什么要单列一行而不是并进"最近一次":一个是"这一次注入了什么",一个是
// "一共命中几次、每请求花多少钱" —— 回答的是两个不同的问题,混在一行会都读不清。
func ledgerStatusLine(ms sdk.MemoryService) string {
	lg, ok := ms.(sdk.MemoryInjectLedger)
	if !ok {
		return ""
	}
	snap := lg.InjectLedger()
	if snap.Line == "" {
		return ""
	}
	return "\n  成本账(按请求):" + snap.Line
}

// memoryProbe `/memory probe <一句话>`:如果现在问这句,会注入什么。
//
// 用途:把"记忆好不好使"从一次性的人工核对表变成可复现命令 —— 10 条真实问句逐条跑,
// 命中/未命中/无关三分类。**它只是诊断面**:输出不进上下文,也不写账本。
func (h *Host) memoryProbe(ms sdk.MemoryService, arg string) (string, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return "", errString("用法:/memory probe <一句话>(按这句话试检索,看会注入什么;不进上下文)")
	}
	pb, ok := ms.(sdk.MemoryProbe)
	if !ok {
		return "", errString("该构建不支持试查(ctx.memory 未实现 MemoryProbe)")
	}
	res, err := pb.Probe(arg)
	if err != nil {
		return "", errString("试查失败:" + err.Error())
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "试查「%s」:相关 %d 条,本次尾部预算 %d 字节", res.Query, res.Total, res.Budget)
	if len(res.Hits) == 0 {
		sb.WriteString("\n  零命中(库里没有与这句话词面相近的条目;换个说法或用 /memory list 看全部)")
	} else {
		injected := 0
		for i, hit := range res.Hits {
			mark := "-"
			why := ""
			switch {
			case hit.Stable:
				mark, why = "=", "(已在稳定块里,尾部不重复注入)"
			case hit.Selected:
				mark, why = "✓", "(会注入)"
				injected++
			default:
				why = "(分数够但预算/topK 挤不进)"
			}
			fmt.Fprintf(&sb, "\n  %s %d. [%s %.2f] %s %s", mark, i+1, hit.Scope, hit.Score, clipProbe(hit.Content), why)
		}
		fmt.Fprintf(&sb, "\n  本轮会注入 %d 条 / 共 %d 条相关", injected, res.Total)
		if res.Truncated {
			sb.WriteString("(已截断:加大 top_k 或 retrieve_budget 可多放)")
		}
	}
	if len(res.Terms) > 0 {
		sb.WriteString("\n  参与打分:" + strings.Join(res.Terms, " "))
	}
	if len(res.Ignored) > 0 {
		sb.WriteString(";丢弃:" + strings.Join(res.Ignored, " "))
	}
	return sb.String(), nil
}

// clipProbe 试查结果里的正文:压成一行并截断(诊断面一行一条,别把整条记忆铺满屏)。
func clipProbe(s string) string {
	const max = 60
	// 工具写入的条目理论上可以带换行:铺进输出会把"一行一条"的版面撑坏。
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// memoryScope `/memory scope [<一句话>|--clear]`:项目记忆的「本文件收录什么」。
//
// 为什么独立子命令而不并进 add:它描述的是**文件级的边界**(哪些该写这里),与
// 「记一条」是两件事 —— 混在 add 后面会让人以为它是一条记忆。
// 为什么不由模型写:自动生成范围 = 又一个静默提权入口(MemoryProjectScope 注释同源)。
func (h *Host) memoryScope(ms sdk.MemoryService, arg string) (string, error) {
	ps, ok := ms.(sdk.MemoryProjectScope)
	if !ok {
		return "", errString("该构建不支持收录范围(ctx.memory 未实现 MemoryProjectScope)")
	}
	arg = strings.TrimSpace(arg)
	if arg == "" {
		cur, err := ps.ProjectScope()
		if err != nil {
			return "", errString("读取收录范围失败:" + err.Error())
		}
		if cur == "" {
			return "本项目还没设收录范围(写这个文件的人和模型只能靠猜该写什么)。\n" +
				"  /memory scope <一句话>  设置,如「只收编译/测试/发布约定,不收个人偏好」", nil
		}
		return "本项目收录范围:" + cur + "\n" +
			"  /memory scope <新描述>  改写;/memory scope --clear  清除", nil
	}
	if arg == "--clear" {
		if err := ps.SetProjectScope(""); err != nil {
			return "", errString("清除失败:" + err.Error())
		}
		return "已清除本项目的收录范围(注入里那一行不再出现)", nil
	}
	if err := ps.SetProjectScope(arg); err != nil {
		return "", errString(err.Error())
	}
	return "已设置本项目收录范围:" + arg +
		"\n(它会作为「本项目记忆」小节的一行出现在系统提示里;本项目还没有任何项目级记忆时这一行不会单独出现 —— 先用 `/memory add --project` 记一条;写错就重设或 --clear)", nil
}

// memoryStatus 概览:开关 + 两条记忆的数量 + 预算 + **最近一次自动调取**。
//
// 为什么要带自动调取段:记忆系统最难的判断不是"有没有记忆",而是三种空结果的区别 ——
// 没记忆 / 没命中 / 命中但被预算截掉。三种的下一步动作完全不同,所以必须可见。
func (h *Host) memoryStatus(ms sdk.MemoryService) (string, error) {
	cand := ""
	if cs, ok := ms.(sdk.MemoryCandidates); ok {
		used, limit, today, todayLimit := cs.CandidateQuota()
		if used > 0 {
			cand = fmt.Sprintf(",待确认候选 %d 条(上限 %d;今日已提 %d/%d)", used, limit, today, todayLimit)
		}
	}
	return fmt.Sprintf("记忆:%s;用户级 %d 条,本项目 %d 条%s;注入预算 %d 字节%s%s%s%s%s\n  /memory status     本页概览(含最近一次自动调取)\n  /memory add <内容>  记住一条\n  /memory list       看全部(新的在前)\n  /memory rm <序号>  删一条\n  /memory rm --from <会话>  按来源整段删\n  /memory on|off     开/关注入\n  /memory propose <内容>  提一条候选(确认后才进上下文)\n  /memory candidates / accept <序号> / accept-all / reject <序号>\n  /memory list --kind <类型> --auto --stale <天数>  过滤(自动写入的一眼可辨)\n  /memory history    看历史语料(只读,来源:mnemo 历史库)\n  /memory import <文件>  导入 mnemo sync export 的结论层(一次性)\n  /memory export [路径]  把结论层导成可读可改的 markdown(默认落数据根)\n  /memory prune [天数]  清理会话检索库(默认保留 180 天;结论层记忆不动)\n  /memory extract status  自动提取状态(该能力已下线:本构建不接大模型)",
		onoff(ms.Enabled()), len(ms.List()), len(h.memoryProjectLines(ms)), cand, ms.Budget(),
		retrieveStatusLine(ms), ledgerStatusLine(ms), extractStatusLine(ms), failTriggerStatusLine(ms), toolStatsLine(ms)), nil
}

// memoryListFiltered `/memory list [--kind <类型>] [--auto] [--stale <天数>]`。
//
// 过滤交给 internal/memory 的 DisplayLines(与面板同一份渲染),这里只解析参数并回一句
// "过滤中 N/M 条" —— 不说明筛选口径的话,用户会以为"记忆少了"。
func (h *Host) memoryListFiltered(ms sdk.MemoryService, args []string) (string, error) {
	var opt sdk.MemoryListOptions
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--kind":
			if i+1 >= len(args) {
				return "", errString("用法:/memory list [--kind <preference|convention|decision|pitfall|env>] [--auto] [--stale <天数>]")
			}
			opt.Kind = args[i+1]
			i++
		case "--auto":
			opt.AutoOnly = true
		case "--stale":
			if i+1 >= len(args) {
				return "", errString("--stale 需要天数,如 --stale 180")
			}
			n, err := strconv.Atoi(args[i+1])
			if err != nil || n <= 0 {
				return "", errString("--stale 需正整数天数")
			}
			opt.StaleDays = n
			i++
		default:
			return "", errString("未知参数 " + args[i] + ";用法:/memory list [--kind <类型>] [--auto] [--stale <天数>]")
		}
	}
	if opt.Kind != "" && !memory.ValidKinds[opt.Kind] {
		return "", errString("未知类型 " + opt.Kind + "(preference|convention|decision|pitfall|env)")
	}
	if opt.Kind == "" && !opt.AutoOnly && opt.StaleDays == 0 {
		return h.memoryList(ms) // 无过滤 = 既有行为(逐字不变)
	}
	fl, ok := ms.(sdk.MemoryFilteredList)
	if !ok {
		return "", errString("该构建不支持过滤(旧版本),只能用 /memory list")
	}
	lines, err := fl.ListFiltered(opt)
	if err != nil {
		return "", errString("读取记忆失败:" + err.Error())
	}
	c := fl.Counts()
	if len(lines) == 0 {
		return fmt.Sprintf("没有符合条件的记忆(共 %d 条;换个条件试试,/memory list 看全部)", c.User+c.Project), nil
	}
	// 过滤视图**不编号**(上面的 ListFiltered 已按 NoIndex 渲染):删除仍用全量序号,
	// 不说清的话用户会拿过滤后的"第 1 条"去 rm,删到的是另一条。
	return fmt.Sprintf("过滤中 %d/%d 条(用户级,不编号;删除请先用 /memory list 定位):\n  %s",
		len(lines), c.User, strings.Join(lines, "\n  ")), nil
}

// projectAdder 可选扩展:写项目级记忆(host-memory 实现;未实现 ⇒ 命令面显式报错)。
type projectAdder interface {
	AddProject(content, source string) error
}

// toolStatsLine 模型自记次数(未实现窄接口的构建不显示)。
//
// 只报数不做联动:工具已外部化(改它要重跑发行矩阵),而"模型自己记了什么"先能看见
// 就已经解决了"完全不知道"的问题。
func toolStatsLine(ms sdk.MemoryService) string {
	ts, ok := ms.(sdk.MemoryToolStats)
	if !ok {
		return ""
	}
	if n := ts.ModelRememberCount(); n > 0 {
		return fmt.Sprintf("\n  模型自记:本会话 memory 工具 remember %d 次(工具直写 jsonl,与上面两条链路的文件不同)", n)
	}
	return ""
}

// extractStatusLine status 里的自动提取段(未实现窄接口的构建不显示)。
func extractStatusLine(ms sdk.MemoryService) string {
	es, ok := ms.(sdk.MemoryExtractStats)
	if !ok {
		return ""
	}
	return "\n  " + extractStatusText(es)
}

// memoryExtract 自动提取的开关与状态:`/memory extract on|off|status`。
//
// 为什么要能单独关提取(而不是只关注入):注入是"读"、提取是"写"。想保留已记的东西
// 但不想再自动攒新的,只关这一个。
func (h *Host) memoryExtract(ms sdk.MemoryService, arg string) (string, error) {
	es, ok := ms.(sdk.MemoryExtractStats)
	if !ok {
		return "", errString("该构建不支持自动提取(ctx.memory 未实现 MemoryExtractStats)")
	}
	switch strings.ToLower(strings.TrimSpace(arg)) {
	case "on":
		// 2026-12 能力变更:自动提取靠"规则闸命中后花一次小请求"产出记忆,
		// 而本批把记忆检索改为内嵌引擎+恒 base 档(零模型)。留着这条只会让人以为
		// 开了就有用 —— 明确拒绝,并指到手工路径。
		return "", errString("自动提取已下线(本构建不接大模型):已被规则闸拦下的记忆请用 /memory add 手记,或 /memory propose 提候选")
	case "off":
		prefs.Update(func(p *prefs.Prefs) { p.MemoryExtractOff = true })
		return "自动提取已关闭(该能力已下线,此开关不会再有任何效果;保留它是为了不让人以为它坏了)", nil
	case "", "status":
		return extractStatusText(es), nil
	default:
		return "", errString("用法:/memory extract status|off(自动提取已下线,on 不再可用)")
	}
}

// memoryExport `/memory export [路径] [--force]`:把**结论层**导成一份可读可改的 markdown。
//
// 不给路径就落 $GAH_HOME/memory/exports/memory-<时间戳>.md;给了就写到那儿(桌面端
// 让用户选目录走的就是这条路)。范围只到 user.md / projects/*.md —— 历史语料不进来
// (otherwise 回流时分不清哪条是自己确认过的结论)。
//
// 两道拒绝(2026-12-13 审查):目标落在结论层内一律不收(那是事实源,写进去就把
// user.md 换成含全部项目的汇总文档);目标已存在且没 `--force` 也不收(不静默盖掉
// 用户手改过的文件)。
func (h *Host) memoryExport(args string) (string, error) {
	args = strings.TrimSpace(args)
	force := false
	if strings.HasSuffix(args, "--force") {
		force = true
		args = strings.TrimSpace(strings.TrimSuffix(args, "--force"))
	}
	path := args
	explicit := path != ""
	if !explicit {
		path = memory.DefaultExportPath()
	}
	doc, err := memory.WriteExport(path, memory.ExportWriteOptions{Overwrite: force})
	if err != nil {
		switch {
		case errors.Is(err, memory.ErrExportPathProtected):
			return "", errString("导出落点不能是结论层文件(user.md / projects/<项目>.md):那是可编辑的事实源," +
				"导出物是含全部项目的汇总副本,写进去会把单一事实源换掉。请换一个路径(默认落点在数据根 exports/ 下)")
		case errors.Is(err, memory.ErrExportExists):
			return "", errString(fmt.Sprintf("%s 已存在:覆盖请显式加 --force(导出物会被手改后贴回,不静默盖)", path))
		}
		return "", errString("导出失败: " + err.Error())
	}
	where := path
	if !explicit {
		where = path + "(默认落点:数据根内,不落进工作区)"
	}
	return fmt.Sprintf("已导出结论层 %d 条(覆盖 %d 份文件)到:\n  %s\n"+
		"范围 = user.md 与 projects/<项目>.md;不含历史语料。改完可直接贴回对应文件(导出物里每节都带源文件路径)。",
		doc.Entries, doc.Files, where), nil
}

// memoryImport `/memory import <文件>`:把 `mnemo sync export` 的 NDJSON 结论层导进本机库。
//
// 为什么是命令而不是自动:导入是**一次性**动作,且它会改变检索语料 —— 用户应当明确说
// "把这台机器的结论搬过来",而不是某天发现历史笔记自己出现了。
func (h *Host) memoryImport(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errString("用法:/memory import <文件>(mnemo sync export 的 NDJSON 产物)")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", errString("打不开文件: " + err.Error())
	}
	defer f.Close()
	st, err := memostore.Open()
	if err != nil {
		return "", errString("记忆库打开失败: " + err.Error())
	}
	defer st.Close()
	rep, err := st.ImportSyncNDJSON(f)
	if err != nil {
		return "", errString("导入失败(已导入的部分保留): " + err.Error())
	}
	notes, facts, pages, _ := st.SyncStats()
	return fmt.Sprintf("导入完成:笔记 +%d(重复 %d)、事实 +%d(重复 %d)、页 +%d(重复 %d);"+
		"跳过 %d 行(合成问/声明边/坏行)。\n当前历史语料共 %d 条笔记 / %d 条事实 / %d 个页;"+
		"它们**只读**,不进上下文、不参与候选/回填(看用 /memory history)",
		rep.Notes, rep.NotesDup, rep.Facts, rep.FactsDup, rep.Pages, rep.PagesDup, rep.Skipped,
		notes, facts, pages), nil
}

// memoryHistory `/memory history`:看从旧库导入的历史语料(**只读**,不参与注入/候选/回流)。
//
// 为什么单独一个子命令而不是混进 list:两者的生命周期与权限完全不同 ——
// gah 结论层可写可删、会进上下文;历史语料只读、只当检索语料。混在一起列,
// 用户删一条"记忆"时会不知道删掉的是哪一类。
func (h *Host) memoryHistory(arg string) (string, error) {
	st, err := memostore.OpenRead()
	if err != nil {
		return "还没有会话/历史语料(记忆库未建立)", nil
	}
	defer st.Close()
	notes, err := st.History().List(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(arg), "--project")), 50)
	if err != nil {
		return "", errString("读历史语料失败: " + err.Error())
	}
	if len(notes) == 0 {
		return "历史语料为空(没有从旧库导入的笔记)", nil
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "历史语料 %d 条(来源:%s;**只读**,不进上下文、不参与候选/回填)\n", len(notes), memostore.SourceHistory)
	for i, n := range notes {
		fmt.Fprintf(&sb, "  %d. [%s] %s · %s\n", i+1, n.Source, n.Kind, clipLine(n.Text, 80))
	}
	return sb.String(), nil
}

// clipLine 单行截断(列表展示用)。
func clipLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

// memoryPrune `/memory prune [天数]`:清理会话检索库里的旧会话(结论层记忆不动)。
func (h *Host) memoryPrune(arg string) (string, error) {
	days := 0 // 0 = 默认保留期(180 天)
	if a := strings.TrimSpace(arg); a != "" {
		n, err := strconv.Atoi(a)
		if err != nil || n < 1 {
			return "", errString("用法:/memory prune [保留天数](默认 180 天;只清会话检索库,不动 user.md/projects/*.md)")
		}
		days = n
	}
	st, err := memostore.Open()
	if err != nil {
		return "", errString("会话检索库打开失败: " + err.Error())
	}
	defer st.Close()
	rep, err := st.Prune(days)
	if err != nil {
		return "", errString("清理失败: " + err.Error())
	}
	if rep.Sessions == 0 {
		return fmt.Sprintf("会话检索库无需清理(保留期 %d 天,没有更早的会话)", rep.Days), nil
	}
	return fmt.Sprintf("已清理 %d 个会话 / %d 条事件(保留期 %d 天);结论层记忆(user.md、projects/*.md)未动",
		rep.Sessions, rep.Events, rep.Days), nil
}

// extractStatusText 提取开关 + 最近一次提取的观测值 + 当日账本。
func extractStatusText(es sdk.MemoryExtractStats) string {
	state := "开"
	if !es.ExtractEnabled() {
		state = "关"
	}
	snap := es.LastExtract()
	var sb strings.Builder
	sb.WriteString("自动提取:" + state)
	if snap.At.IsZero() {
		sb.WriteString(";本会话还没触发过(规则闸未命中或还没跑回合)")
	} else {
		switch {
		case snap.Skipped != "":
			sb.WriteString(";最近一次**没做成**(" + snap.Skipped + ")")
			if snap.Err != "" {
				sb.WriteString(":" + snap.Err)
			}
		case snap.RuleHit == "":
			sb.WriteString(";最近一次规则闸未命中(未花费模型请求)")
		default:
			fmt.Fprintf(&sb, ";最近一次命中「%s」:产出 %d 条,直写 %d,候选 %d,丢弃 %d",
				snap.RuleHit, snap.Produced, snap.Written, snap.Candidate, snap.Dropped)
			if snap.Model != "" {
				sb.WriteString(";模型 " + snap.Model)
			}
		}
	}
	if st, err := memory.LoadExtractState(); err == nil {
		sb.WriteString("\n  " + st.FormatState())
	} else {
		sb.WriteString("\n  (账本读取失败:" + err.Error() + ")")
	}
	return sb.String()
}

// retrieveStatusLine 最近一次自动调取的观测值(未实现该窄接口的构建不显示这一段)。
//
// 口径要点:系统提示里的"稳定块"(最近 N 条)与本轮"尾部追加"(按话题检索、已去重)是两件事。
// 只报后者会让人误以为"记忆没生效",所以两个数都要在。
func retrieveStatusLine(ms sdk.MemoryService) string {
	rs, ok := ms.(sdk.MemoryRetrieveStats)
	if !ok {
		return ""
	}
	st := rs.LastInject()
	mode := rs.RetrieveMode()
	if st.At.IsZero() {
		return fmt.Sprintf("\n  自动调取:%s(本次会话还没跑过回合,暂无观测值)", mode)
	}
	stable := fmt.Sprintf("稳定块 %d 条", st.Stable)
	switch {
	case st.Items > 0 && st.Truncated:
		return fmt.Sprintf("\n  自动调取:%s;%s;本轮追加 %d 条(相关 %d 条,其余超预算),%d 字节;查询:%s",
			st.Mode, stable, st.Items, st.Total, st.Bytes, clipQuery(st.Query))
	case st.Items > 0:
		return fmt.Sprintf("\n  自动调取:%s;%s;本轮追加 %d 条,%d 字节;查询:%s",
			st.Mode, stable, st.Items, st.Bytes, clipQuery(st.Query))
	case st.Total > 0:
		return fmt.Sprintf("\n  自动调取:%s;%s;命中 %d 条但都已在稳定块里或放不进预算(未追加);查询:%s",
			st.Mode, stable, st.Total, clipQuery(st.Query))
	default:
		return fmt.Sprintf("\n  自动调取:%s;%s;本轮未命中(有记忆但与本轮查询无关);查询:%s",
			st.Mode, stable, clipQuery(st.Query))
	}
}

// clipQuery 回显查询时截短(命令回执不是日志,不需要整段粘贴)。
func clipQuery(q string) string {
	q = strings.TrimSpace(q)
	r := []rune(q)
	if len(r) > 40 {
		return string(r[:40]) + "…"
	}
	if q == "" {
		return "(无查询:回退全量注入)"
	}
	return q
}

// mustMemoryCandidates 列候选(出错时回一句说明,不吞错误 —— 命令回执是唯一反馈面)。
func mustMemoryCandidates(h *Host, cs sdk.MemoryCandidates) string {
	out, err := h.memoryCandidatesVia(cs)
	if err != nil {
		return "(候选列表读取失败:" + err.Error() + ")"
	}
	return out
}

// memoryCandidatesVia 列出候选(已取到能力后的实现)。
func (h *Host) memoryCandidatesVia(cs sdk.MemoryCandidates) (string, error) {
	used, limit, today, todayLimit := cs.CandidateQuota()
	lines := cs.ListCandidates()
	if used == 0 {
		return fmt.Sprintf("候选池是空的。用 /memory propose <内容> 提一条 —— 候选**不进上下文**,"+
			"确认(accept)之后才生效。\n额度:今日 %d/%d,池子 %d/%d", today, todayLimit, used, limit), nil
	}
	return fmt.Sprintf("待确认候选 %d 条(新的在前;**都不进上下文**):\n  %s\n"+
		"  /memory accept <序号>   转正为记忆\n  /memory accept-all      全部转正\n"+
		"  /memory reject <序号>   丢弃\n额度:今日 %d/%d,池子 %d/%d",
		used, strings.Join(lines, "\n  "), today, todayLimit, used, limit), nil
}

// memoryCandidates2 取候选能力(未实现 ⇒ 显式错误,不假装"没有候选")。
func (h *Host) memoryCandidates2(ms sdk.MemoryService) (sdk.MemoryCandidates, error) {
	cs, ok := ms.(sdk.MemoryCandidates)
	if !ok {
		return nil, errString("该构建的 ctx.memory 不支持候选池(候选功能未装配)")
	}
	return cs, nil
}

// memoryCandidates 列出候选池 + 用量。回执里带上「能不能提」的额度,免得提了才知道。
func (h *Host) memoryCandidates(ms sdk.MemoryService) (string, error) {
	cs, err := h.memoryCandidates2(ms)
	if err != nil {
		return "", err
	}
	return h.memoryCandidatesVia(cs)
}

// memoryAcceptReject /memory accept <序号>|reject <序号>|accept-all|reject-all
func (h *Host) memoryAcceptReject(ms sdk.MemoryService, sub string, args []string, rest string) (string, error) {
	cs, err := h.memoryCandidates2(ms)
	if err != nil {
		return "", err
	}
	raw := strings.TrimSpace(rest)
	if raw == "" && len(args) > 0 {
		raw = strings.TrimSpace(args[0])
	}
	// accept-all / reject-all 不带序号也合法(第一次敲 sub 时 rest 为空)
	if raw == "" {
		if sub == "accept" {
			return "", errString("用法:/memory accept <序号>(序号见 /memory candidates)")
		}
		return "", errString("用法:/memory reject <序号>(序号见 /memory candidates)")
	}
	idx, cerr := strconv.Atoi(raw)
	if cerr != nil {
		return "", errString("序号要是一个数字(见 /memory candidates)")
	}
	if sub == "accept" {
		row, err := cs.AcceptCandidate(idx)
		if err != nil {
			return "", errString(err.Error())
		}
		return "已转正为记忆:" + row, nil
	}
	row, err := cs.RejectCandidate(idx)
	if err != nil {
		return "", errString(err.Error())
	}
	return "已丢弃候选(没有进记忆):" + row, nil
}

func (h *Host) memoryList(ms sdk.MemoryService) (string, error) {
	lines := ms.List()
	proj := h.memoryProjectLines(ms)
	// 「还没有记忆」只在**两级都空**时才能说:只有项目级记忆时说这句,用户会以为
	// `/memory project` 里看到的那条不存在(它确实存在,只是用户级为空)。
	if len(lines) == 0 {
		if len(proj) == 0 {
			return "还没有记忆。用 /memory add <内容> 记一条(比如「报告里的图表用蓝灰配色,不要渐变」)。", nil
		}
		return "用户级还没有记忆;本项目有:\n  " + strings.Join(proj, "\n  "), nil
	}
	out := "记忆(新的在前,共 " + itoa(len(lines)) + " 条):\n  " + strings.Join(lines, "\n  ")
	if len(proj) > 0 {
		out += "\n本项目:\n  " + strings.Join(proj, "\n  ")
	}
	return out, nil
}

// memoryRemove /memory rm <序号> | /memory rm --from <会话>
func (h *Host) memoryRemove(ms sdk.MemoryService, args []string, rest string) (string, error) {
	// --from <会话>:按来源整段删
	if strings.HasPrefix(rest, "--from") {
		src := strings.TrimSpace(strings.TrimPrefix(rest, "--from"))
		if src == "" && len(args) > 1 {
			src = strings.TrimSpace(args[1])
		}
		if src == "" {
			return "", errString("用法:/memory rm --from <会话标识>")
		}
		n, err := ms.RemoveBySource(src)
		if err != nil {
			return "", errString(err.Error())
		}
		if n == 0 {
			return "没有来自该会话的记忆(" + src + ")", nil
		}
		return fmt.Sprintf("已删掉来自会话 %s 的 %d 条记忆(其他来源不受影响)", src, n), nil
	}
	if rest == "" {
		return "", errString("用法:/memory rm <序号>(序号见 /memory list)")
	}
	idx, err := strconv.Atoi(rest)
	if err != nil {
		return "", errString("序号要是一个数字(见 /memory list)")
	}
	line, err := ms.Remove(idx)
	if err != nil {
		return "", errString(err.Error())
	}
	return line, nil
}

func (h *Host) memoryProjectLines(ms sdk.MemoryService) []string {
	type withProject interface {
		ListProject() []string
	}
	if p, ok := ms.(withProject); ok {
		return p.ListProject()
	}
	return nil
}

func onoff(on bool) string {
	if on {
		return "开启(每轮带进上下文)"
	}
	return "已关闭(记忆仍留着,只是不注入)"
}

func itoa(n int) string { return strconv.Itoa(n) }
