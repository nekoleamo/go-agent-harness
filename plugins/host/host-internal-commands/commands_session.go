// 本文件:compact / reload / stop / export / session / workspace 命令族(会话与导出)。

package hostintcmd

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

func (h *Host) cmdCompact(args []string) (string, error) {
	// 空闲闸门(第一百六十七批):回合进行中不做压缩 —— 它改写的是模型**本轮**看到的
	// 上下文,中途动刀会让下一步请求和上一步不是同一份历史。拒绝要明说,不排队。
	if reason, blocked := sdk.MaintenanceBlocked(h.c); blocked {
		return "", errString("/compact: " + reason)
	}
	var sessions sdk.SessionLog
	if err := h.c.Inject("ctx.sessions", &sessions); err != nil {
		return "", errString("ctx.sessions 未装配")
	}
	cs, ok := sessions.(sdk.CompactService)
	if !ok {
		return "", errString("手动压缩不可用: 会话日志未实现 CompactService(host-session-log)")
	}
	prompt := strings.Join(args, " ")
	summary, folded, err := cs.Compact(prompt)
	if err != nil {
		return "", errString("/compact: " + err.Error())
	}
	if folded <= 0 {
		return "无可压缩历史(会话较短或已是最新;超出预算时仍会自动压缩)", nil
	}
	return compactSummaryLine(summary, folded), nil
}

// compactSummaryLine 压缩结果回显文案(折叠事件数 + 单行截断摘要;纯函数)。
func compactSummaryLine(summary string, folded int) string {
	s := strings.Join(strings.Fields(summary), " ")
	if n := len([]rune(s)); n > 160 {
		s = string([]rune(s)[:159]) + "…"
	}
	return fmt.Sprintf("已折叠 %d 条事件为滚动摘要。当前摘要: %s", folded, s)
}

func (h *Host) cmdReload(_ []string) (string, error) {
	var sp sdk.SystemPromptService
	if err := h.c.Inject("ctx.systemPrompt", &sp); err != nil {
		return "", errString("ctx.systemPrompt 未装配")
	}
	rl, ok := sp.(sdk.ReloadableInstructions)
	if !ok {
		return "", errString("指令重载不可用: SystemPromptService 未实现 ReloadableInstructions")
	}
	if err := rl.ReloadInstructions(); err != nil {
		return "", errString("/reload 失败(旧值保留): " + err.Error())
	}
	// 角色定义连带重读(可选):启用了角色插件时,手改 roles/<id>/AGENTS.md 也要生效 ——
	// 否则用户会遇到“改了文件但下一轮没变”的静默失信(D5)。
	rolesReloaded := false
	var rs sdk.RoleService
	if err := h.c.Inject("ctx.roles", &rs); err == nil {
		if rr, ok := rs.(sdk.ReloadableRoles); ok {
			if err := rr.ReloadRoles(); err != nil {
				return "", errString("/reload 失败(角色重读出错,指令已重载): " + err.Error())
			}
			rolesReloaded = true
		}
	}
	if rolesReloaded {
		return "已热重载指令文件(全局/项目层级/附加)与角色定义(身份句/工作规则/技能挂载;下次回合的 system prompt 生效)", nil
	}
	return "已热重载指令文件(全局/项目层级/附加;下次回合的 system prompt 生效)", nil
}

// cmdStop 取消当前回合(经 ctx.turnControl;未装配/无运行中回合时给出明确回执)。
func (h *Host) cmdStop(_ []string) (string, error) {
	var tc sdk.TurnControl
	if err := h.c.Inject("ctx.turnControl", &tc); err != nil || tc == nil {
		return "", fmt.Errorf("回合取消服务未装配(ctx.turnControl):无 host-agent-loop 时不可用")
	}
	if !tc.Running() {
		return "当前没有运行中的回合。", nil
	}
	tc.Cancel()
	return "⏹ 已请求停止当前回合。", nil
}

func (h *Host) cmdExport(args []string) (string, error) {
	var sessions sdk.SessionLog
	if err := h.c.Inject("ctx.sessions", &sessions); err != nil {
		return "", errString("ctx.sessions 未装配")
	}
	path := ""
	if len(args) > 0 {
		path = args[0]
	} else {
		var cs sdk.CwdSessions
		if err := h.c.Inject("ctx.cwdSessions", &cs); err == nil {
			path = cs.Path()
		}
	}
	evs := sessions.Replay()
	if path == "" {
		return "会话事件数: " + fmt.Sprint(len(evs)), nil
	}
	// B2:path 以 .html 结尾 → 自包含 HTML 渲染(对齐 pi /export HTML);否则 jsonl(既有语义)
	// 写盘层先拒 URL 形态路径(与 tool-files / policy-guard 同一裁决点 sdk.LooksLikeURLPath):
	// 真机事故:模型把网页地址当文件路径交给 /export,filepath.Clean 把 `//` 折成 `/`,
	// 于是在工作区里长出 `https:/host/docs/…` 垃圾目录树。不给静默产物,显式失败。
	if sdk.LooksLikeURLPath(path) {
		return "", errString("导出目标是网址形态,不是本地路径:" + path + "(要导出网页请给 <路径>.html)")
	}
	htmlOut := strings.HasSuffix(strings.ToLower(path), ".html")
	var out []byte
	if htmlOut {
		out = []byte(renderSessionHTML(evs))
	} else {
		var sb strings.Builder
		for _, ev := range evs {
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			sb.Write(b)
			sb.WriteByte('\n')
		}
		out = []byte(sb.String())
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", errString("导出失败: " + err.Error())
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return "", errString("导出失败: " + err.Error())
	}
	msg := fmt.Sprintf("已导出 %d 条事件 → %s", len(evs), path)
	// 导出 HTML 后默认自动打开(缺省开:导出的下一步必然是打开它;env GAH_EXPORT_OPEN=0 /
	// data.export_open_browser=false 关)。打不开只提示不报错 —— 文件已写好,导出本身是成功的。
	if htmlOut && shouldOpenExportBrowser(h.m) {
		if err := openPath(path); err != nil {
			msg += "(自动打开浏览器失败:" + err.Error() + ";可手动打开)"
		} else {
			msg += "(已在浏览器打开)"
		}
	} else if len(args) > 0 {
		// 显式给了非 .html 路径:想要网页的人往往以为“导出=自动打开”,直接告诉他怎么拿到。
		msg += "(非 .html 后缀按 jsonl 导出,不会打开浏览器;要看网页请用 <路径>.html)"
	}
	return msg, nil
}

func (h *Host) cmdSession(args []string) (string, error) {
	var cs sdk.CwdSessions
	if err := h.c.Inject("ctx.cwdSessions", &cs); err != nil {
		return "", errString("ctx.cwdSessions 未装配: " + err.Error())
	}
	if len(args) < 1 {
		return "", errString("/session list|switch|new|current")
	}
	switch args[0] {
	case "list":
		rows := "当前会话: " + cs.Current() + "\n已有会话:"
		list := cs.List()
		if len(list) == 0 {
			rows += " (无)"
		}
		for _, k := range list {
			rows += "\n  " + k
		}
		return rows, nil
	case "current":
		return "当前项目: " + cs.Current() +
			"\n当前会话: " + orDefault(sessionLabel(cs), "主会话") +
			"\n落盘: " + cs.Path(), nil
	case "new":
		id, err := cs.New()
		if err != nil {
			return "", errString(err.Error())
		}
		return "已新建会话 " + id + "(空历史,后续对话记入新会话)", nil
	case "switch":
		if len(args) < 2 {
			return "", errString("/session switch <会话 id>(二级选择或手动输入;main=主会话)")
		}
		id := args[1]
		if id == "main" {
			id = "" // 主会话(跨期共享历史)
		}
		if err := cs.Open(id); err != nil {
			return "", errString("切换失败: " + err.Error())
		}
		return "已切换到会话 " + orDefault(cs.CurrentSession(), "主会话"), nil
	default:
		return "", errString("/session switch|new|current")
	}
}

// sessionSwitchOptions /session switch 的二级动态枚举(主会话用 main 标识)。
func (h *Host) sessionSwitchOptions(picked []string) []sdk.Option {
	if len(picked) < 2 || picked[1] != "switch" {
		return nil
	}
	var cs sdk.CwdSessions
	if err := h.c.Inject("ctx.cwdSessions", &cs); err != nil {
		return nil
	}
	var opts []sdk.Option
	for _, si := range cs.Sessions() {
		v := si.ID
		if v == "" {
			v = "main"
		}
		opts = append(opts, sdk.Option{Value: v, Desc: sessionDesc(si)})
	}
	return opts
}

// sessionLabel 当前会话展示标签:显示名优先,无名称回退会话 id。
func sessionLabel(cs sdk.CwdSessions) string {
	if n := cs.SessionName(); n != "" {
		return n
	}
	return cs.CurrentSession()
}

// sessionDesc 会话选项描述(主会话标注跨期共享;切换会话带修改时间与事件条数)。
func sessionDesc(si sdk.SessionInfo) string {
	main := si.ID == ""
	label := si.Name
	switch {
	case label == "" && main:
		label = "主会话"
	case label == "":
		label = "会话 " + si.ID
	case main:
		label += "(主会话)"
	}
	if !main {
		if si.MTime > 0 {
			label += " · " + time.Unix(si.MTime, 0).Format("01-02 15:04")
		}
		if si.Frames >= 0 {
			label += " · " + fmt.Sprint(si.Frames) + " 条"
		}
	}
	return label
}

// workspaceNewSentinel 选择器哨兵项:选中后进入二级自由断点输入新目录路径。
const workspaceNewSentinel = "__new_dir__"

// workspaceOptions /workspace 一级枚举:最近使用工作区 + 哨兵“输入新目录路径…”。
func (h *Host) workspaceOptions([]string) []sdk.Option {
	var cs sdk.CwdSessions
	if err := h.c.Inject("ctx.cwdSessions", &cs); err != nil {
		return nil
	}
	recs := cs.RecentProjects()
	if len(recs) == 0 {
		return nil
	}
	opts := make([]sdk.Option, 0, len(recs)+1)
	for _, r := range recs {
		opts = append(opts, sdk.Option{Value: r.Dir, Desc: workspaceTimeFmt(r.TS) + " · " + r.Key})
	}
	opts = append(opts, sdk.Option{Value: workspaceNewSentinel, Desc: "输入新目录路径…"})
	return opts
}

// workspaceTimeFmt 最近使用时间显示:今日 = HH:MM,更早 = MM-DD HH:MM。
func workspaceTimeFmt(ts int64) string {
	t := time.Unix(ts, 0)
	if time.Since(t) < 24*time.Hour && t.Day() == time.Now().Day() {
		return t.Format("15:04")
	}
	return t.Format("01-02 15:04")
}

func (h *Host) cmdWorkspace(args []string) (string, error) {
	raw := strings.Join(args, " ")
	raw = strings.TrimSpace(strings.TrimPrefix(raw, workspaceNewSentinel))
	if raw == "" {
		return "", errString("/workspace [目录]")
	}
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		if uh, err := os.UserHomeDir(); err == nil {
			raw = filepath.Join(uh, strings.TrimPrefix(raw, "~"))
		}
	}
	target := raw
	if !filepath.IsAbs(target) {
		abs, err := filepath.Abs(target)
		if err != nil {
			return "", errString("路径解析失败: " + err.Error())
		}
		target = abs
	}
	target = filepath.Clean(target)
	fi, err := os.Stat(target)
	if err != nil {
		return "", errString("/workspace: 目录不存在或不可访问: " + target)
	}
	if !fi.IsDir() {
		return "", errString("/workspace: 非目录: " + target)
	}
	if err := os.Chdir(target); err != nil {
		return "", errString("/workspace: chdir 失败: " + err.Error())
	}
	var cs sdk.CwdSessions
	if err := h.c.Inject("ctx.cwdSessions", &cs); err == nil {
		id, err := cs.SwitchProject(sdk.ProjectKeyFromCwd())
		if err != nil {
			return "", errString("/workspace: 会话切换失败: " + err.Error())
		}
		return "已切换工作区 → " + target + "\n会话 key: " + cs.Current() +
			"(新会话 " + id + ",历史经 /session switch 回溯;工具进程 cwd 于重启后生效)", nil
	}
	return "已切换工作区(未装配 cwdSessions,仅 chdir)→ " + target, nil
}
