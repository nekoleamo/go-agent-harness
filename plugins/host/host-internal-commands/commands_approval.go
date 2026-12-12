// 本文件:thinking / model / sandbox / approval / 档位来源类命令族(命令面与文案)。

package hostintcmd

import (
	"fmt"

	"github.com/nekoleamo/go-agent-harness/internal/prefs"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

func (h *Host) llm() (sdk.LLMService, error) {
	var llm sdk.LLMService
	if err := h.c.Inject("ctx.llm", &llm); err != nil {
		return nil, fmt.Errorf("ctx.llm 未装配: %w", err)
	}
	return llm, nil
}

func (h *Host) cmdThinking(args []string) (string, error) {
	if len(args) < 1 {
		return "", errString("/thinking off|low|medium|high")
	}
	llm, err := h.llm()
	if err != nil {
		return "", errString(err.Error())
	}
	llm.SetThinking(sdk.ParseThinking(args[0]))
	prefs.SetThinking(args[0]) // 偏好持久化(退出即记,与 Web 共享)
	if rt := h.roleThinking(); rt != "" {
		return "会话思考档 -> " + args[0] + "(当前角色已声明 " + rt + ",实际按角色跑;停用角色后本设置生效)", nil
	}
	return "思考等级 -> " + args[0], nil
}

// roleModel / roleThinking 当前角色声明的模型、思考档(未装配 ctx.roles / 未启用角色 / 未声明 → 空串)。
// 为何要在命令里回显:角色的声明每回合都会覆盖会话值,不说明的话命令看起来“执行成功了但没生效”。
func (h *Host) roleModel() string {
	spec, ok := h.currentRole()
	if !ok {
		return ""
	}
	return spec.Model
}

func (h *Host) roleThinking() string {
	spec, ok := h.currentRole()
	if !ok || spec.Thinking == "" {
		return ""
	}
	return sdk.ParseThinking(spec.Thinking).String()
}

// currentRole 当前角色定义(可选依赖:未装配 ctx.roles → ok=false,命令行为与本功能上线前一致)。
func (h *Host) currentRole() (sdk.RoleSpec, bool) {
	var rs sdk.RoleService
	if err := h.c.Inject("ctx.roles", &rs); err != nil || rs == nil {
		return sdk.RoleSpec{}, false
	}
	id := rs.Current()
	if id == "" {
		return sdk.RoleSpec{}, false
	}
	return rs.Get(id)
}

func (h *Host) cmdApproval(args []string) (string, error) {
	var ap sdk.ApprovalService
	if err := h.c.Inject("ctx.approval", &ap); err != nil {
		return "", errString("ctx.approval 未装配: " + err.Error())
	}
	// 无参 = 查看当前档位与它对沙箱有效档的影响(档位联动,见 policy-guard link.go)
	if len(args) < 1 {
		return approvalStatusText(ap, h.sandboxOrNil()), nil
	}
	var mode sdk.ApprovalMode
	switch args[0] {
	case "open":
		mode = sdk.ApprovalOpen
	case "smart":
		mode = sdk.ApprovalSmart
	case "strict":
		mode = sdk.ApprovalStrict
	default:
		return "", errString("/approval open|smart|strict")
	}
	ap.SetMode(mode)
	prefs.SetApproval(string(mode)) // 退出即记(与 Web 共享偏好)
	return approvalStatusText(ap, h.sandboxOrNil()), nil
}

func (h *Host) cmdSandbox(args []string) (string, error) {
	var sb sdk.Sandbox
	if err := h.c.Inject("ctx.sandbox", &sb); err != nil {
		return "", errString("ctx.sandbox 未装配: " + err.Error())
	}
	// 无参 = 查看当前声明档与有效档(联动覆盖时不再静默)
	if len(args) < 1 {
		return sandboxStatusText(sb, h.approvalMode()), nil
	}
	// /sandbox sync [on|off]:审批档 → 沙箱有效档 的联动开关(R10 ②-2)。
	// 无参只回显;开关关掉后沙箱档位独立生效,不再被 approval 覆盖(可见性由 ②-1 解决,
	// 这里解决可控性:此前只能改 config 重启)。
	if args[0] == "sync" {
		return h.sandboxSync(args[1:])
	}
	var mode sdk.SandboxMode
	switch args[0] {
	case "ro":
		mode = sdk.SandboxReadOnly
	case "ws":
		mode = sdk.SandboxWorkspace
	case "full":
		mode = sdk.SandboxFullAccess
	default:
		return "", errString("/sandbox ro|ws|full|sync [on|off]")
	}
	sb.SetMode(mode)
	prefs.SetSandbox(string(mode)) // 退出即记(与 Web 共享偏好)
	return sandboxSetText(sb, h.approvalMode()), nil
}

// sandboxSync 联动开关子命令(无参回显 / on|off 切换 + 退出即记偏好)。
func (h *Host) sandboxSync(args []string) (string, error) {
	sb := h.sandboxOrNil()
	if sb == nil {
		return "", errString("ctx.sandbox 未装配: 无法查看联动开关")
	}
	sc, ok := sb.(sdk.SandboxSync)
	if !ok {
		return "", errString("该沙箱不支持联动开关(仅声明档)")
	}
	if len(args) < 1 {
		return sandboxSyncText(sb, h.approvalMode()), nil
	}
	var on bool
	switch args[0] {
	case "on":
		on = true
	case "off":
		on = false
	default:
		return "", errString("/sandbox sync on|off")
	}
	sc.SetSyncEnabled(on)
	prefs.SetSandboxSync(on) // 退出即记(与 Web 共享偏好)
	return sandboxSyncSetText(sb, on, h.approvalMode()), nil
}

// sandboxOrNil 宽松取沙箱服务(未装配返回 nil:档位回显可降级,命令主功能仍显式报错)。
func (h *Host) sandboxOrNil() sdk.Sandbox {
	var sb sdk.Sandbox
	if err := h.c.Inject("ctx.sandbox", &sb); err != nil {
		return nil
	}
	return sb
}

// approvalMode 当前审批档(未装配返回空串;仅用于回显来源标注,不影响命令语义)。
func (h *Host) approvalMode() sdk.ApprovalMode {
	var ap sdk.ApprovalService
	if err := h.c.Inject("ctx.approval", &ap); err != nil || ap == nil {
		return ""
	}
	return ap.Mode()
}

// sandboxSyncLevel /sandbox 二级参数(sync → on|off;其它子命令无二级,选完即执行)。
func sandboxSyncLevel(picked []string) []sdk.Option {
	if len(picked) < 2 || picked[1] != "sync" {
		return nil
	}
	return []sdk.Option{{Value: "on", Desc: "开启联动:审批档覆盖沙箱有效档"}, {Value: "off", Desc: "关闭联动:沙箱档位独立生效"}}
}

// sandboxSyncText 联动开关回显:开关状态 + 它此刻是否真在覆盖。
// 覆盖与否以 EffectiveMode() 实报为准(不按 approval 猜),语义与沙箱档位回显同一纪律。
func sandboxSyncText(sb sdk.Sandbox, approval sdk.ApprovalMode) string {
	sc, ok := sb.(sdk.SandboxSync)
	if !ok {
		return "沙箱联动: 该沙箱不支持联动开关(仅声明档)"
	}
	if !sc.SyncEnabled() {
		// 关掉联动 ≠ 档位就是声明档:角色收紧仍在作用(第九十二批)
		eff, note := string(sb.Mode()), ""
		if es, ok := sb.(sdk.EffectiveSandbox); ok {
			eff = string(es.EffectiveMode())
		}
		if tierDeviationSource(sb) == sdk.TierSourceRole {
			note = "(角色收紧)"
		}
		return "沙箱联动: off;沙箱档位独立生效,不被审批档覆盖(当前有效档 " + eff + note + ")"
	}
	if es, ok := sb.(sdk.EffectiveSandbox); ok {
		if eff := string(es.EffectiveMode()); eff != string(sb.Mode()) {
			if tierDeviationSource(sb) == sdk.TierSourceRole {
				return "沙箱联动: on;当前有效档 " + eff + "(角色收紧)"
			}
			return "沙箱联动: on;当前有效档 " + eff + "(" + approvalSource(approval) + ")"
		}
	}
	return "沙箱联动: on"
}

// tierDeviationSource 有效档偏离声明档的来源(策略器实现 sdk.EffectiveSource 时自报;
// 未实现 = 旧实现/测试替身,返回空串 → 展示按"联动"口径,与第九十二批之前逐字一致)。
func tierDeviationSource(sb sdk.Sandbox) string {
	if s, ok := sb.(sdk.EffectiveSource); ok {
		return s.EffectiveFrom()
	}
	return ""
}

// approvalDeviation 有效审批档相对声明档的偏离(eff, from);无偏离/无该能力 = ("", "")。
func approvalDeviation(ap sdk.ApprovalService) (string, string) {
	if ap == nil {
		return "", ""
	}
	ea, ok := ap.(sdk.EffectiveApproval)
	if !ok {
		return "", ""
	}
	eff := string(ea.EffectiveMode())
	if eff == string(ap.Mode()) {
		return "", ""
	}
	from := ""
	if s, ok := ap.(sdk.EffectiveSource); ok {
		from = s.EffectiveFrom()
	}
	return eff, from
}

// sandboxSyncSetText 联动开关切换回显(切完立刻报当前有效档:生效与否一眼可见)。
func sandboxSyncSetText(sb sdk.Sandbox, on bool, approval sdk.ApprovalMode) string {
	if !on {
		eff, note := string(sb.Mode()), ""
		if es, ok := sb.(sdk.EffectiveSandbox); ok {
			eff = string(es.EffectiveMode())
		}
		if tierDeviationSource(sb) == sdk.TierSourceRole {
			note = "(角色收紧)"
		}
		return "沙箱联动 -> off;沙箱档位独立生效(当前有效档 " + eff + note + ")"
	}
	if es, ok := sb.(sdk.EffectiveSandbox); ok {
		if eff := string(es.EffectiveMode()); eff != string(sb.Mode()) {
			if tierDeviationSource(sb) == sdk.TierSourceRole {
				return "沙箱联动 -> on;当前有效档 " + eff + "(角色收紧)"
			}
			return "沙箱联动 -> on;当前有效档 " + eff + "(" + approvalSource(approval) + ")"
		}
	}
	return "沙箱联动 -> on"
}

// sandboxStatusText 沙箱档位回显:声明档 + 联动后的有效档(不一致时标注联动来源)。
// 只有实现 sdk.EffectiveSandbox 的沙箱(真实 policy-guard)能给出有效档;
// 桩/旧实现只报声明档——否则就是把「没覆盖」说成「覆盖了」。
// 有效档取自实现本身(而不是按 approval 推测),换实现也不会说错。
func sandboxStatusText(sb sdk.Sandbox, approval sdk.ApprovalMode) string {
	declared := string(sb.Mode())
	es, ok := sb.(sdk.EffectiveSandbox)
	if !ok {
		return "沙箱: " + declared
	}
	eff := string(es.EffectiveMode())
	if eff == declared {
		return "沙箱: " + declared + "(有效一致)"
	}
	if tierDeviationSource(sb) == sdk.TierSourceRole {
		return "沙箱: " + declared + ";有效: " + eff + "(角色收紧)"
	}
	return "沙箱: " + declared + ";有效: " + eff + "(联动来源 " + approvalSource(approval) + ")"
}

// sandboxSetText 切档回显:设置结果落地,被联动覆盖时给出显式提示(不再静默失效)。
func sandboxSetText(sb sdk.Sandbox, approval sdk.ApprovalMode) string {
	declared := string(sb.Mode())
	es, ok := sb.(sdk.EffectiveSandbox)
	if !ok {
		return "沙箱 -> " + declared
	}
	eff := string(es.EffectiveMode())
	if eff == declared {
		return "沙箱 -> " + declared
	}
	if tierDeviationSource(sb) == sdk.TierSourceRole {
		return "沙箱 -> " + declared + ";注意:角色收紧生效,当前有效档 " + eff + ",该设置暂不生效"
	}
	return "沙箱 -> " + declared + ";注意:联动覆盖生效,当前有效档 " + eff + "(" + approvalSource(approval) + "),该设置暂不生效"
}

// approvalSource 联动来源标注(approval=open → "approval=open";未装配 → "审批档联动")。
// 只标注来源,不推断覆盖结果——覆盖结果以 EffectiveMode() 实报为准。
func approvalSource(approval sdk.ApprovalMode) string {
	if approval == "" {
		return "审批档联动"
	}
	return "approval=" + string(approval)
}

// approvalStatusText 审批档回显:档位 + 它对沙箱有效档的影响。
// 沙箱可给有效档时报真实值(覆盖了才显示被联动);否则给固定语义说明(不猜 sync 开关)。
func approvalStatusText(ap sdk.ApprovalService, sb sdk.Sandbox) string {
	mode := sdk.ApprovalMode("")
	if ap != nil {
		mode = ap.Mode()
	}
	txt := "审批: " + string(mode)
	if eff, _ := approvalDeviation(ap); eff != "" {
		txt += ";有效: " + eff + "(角色收紧)"
	}
	if sb == nil {
		return txt
	}
	if es, ok := sb.(sdk.EffectiveSandbox); ok {
		return txt + ";沙箱有效: " + string(es.EffectiveMode())
	}
	switch mode {
	case sdk.ApprovalOpen:
		return txt + "(联动开启时沙箱有效档 = full-access)"
	case sdk.ApprovalStrict:
		return txt + "(联动开启时沙箱有效档 = read-only)"
	}
	return txt
}
