// 本文件:plugins / settings 命令族(装配态与插拔落盘)。

package hostintcmd

import (
	"fmt"

	"github.com/nekoleamo/go-agent-harness/internal/install"
	"github.com/nekoleamo/go-agent-harness/internal/prefs"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

func (h *Host) cmdPlugins(args []string) (string, error) {
	var mgr sdk.PluginManager
	if err := h.c.Inject("ctx.pluginManager", &mgr); err != nil {
		return "", errString("ctx.pluginManager 未装配: " + err.Error())
	}
	if len(args) < 1 {
		return pluginRows(mgr, h.pluginHome()), nil
	}
	switch args[0] {
	case "on", "load":
		if len(args) < 2 {
			return "", errString("/plugins on <id>")
		}
		if err := mgr.Load(args[1]); err != nil {
			return "", errString(err.Error())
		}
		if err := h.persistPlugin(args[1], true); err != nil {
			return "", errString("已加载,但持久化失败: " + err.Error())
		}
		return "已加载并持久启用 " + args[1] + "(重启仍生效)", nil
	case "off", "unload":
		if len(args) < 2 {
			return "", errString("/plugins off <id>")
		}
		if err := mgr.Unload(args[1]); err != nil {
			return "", errString(err.Error())
		}
		if err := h.persistPlugin(args[1], false); err != nil {
			return "", errString("已卸载,但持久化失败: " + err.Error())
		}
		return "已卸载并持久关闭 " + args[1] + "(重启仍关闭)", nil
	case "default":
		if len(args) < 2 {
			return "", errString("/plugins default <id>")
		}
		if err := install.RemoveEntry(install.RuntimePatch(h.pluginHome()), args[1]); err != nil {
			return "", errString(err.Error())
		}
		return "已清除持久覆盖 " + args[1] + "(恢复配置树默认,重启生效)", nil
	case "list", "":
		return pluginRows(mgr, h.pluginHome()), nil
	default:
		return "", errString("/plugins list|on|off|default <id>")
	}
}

// pluginRows 插件列表文本(含持久开关后缀)。
func pluginRows(mgr sdk.PluginManager, home string) string {
	rows := "插件:"
	persist := install.ReadEnablements(install.RuntimePatch(home))
	for _, info := range mgr.List() {
		suffix := ""
		if on, ok := persist[info.ID]; ok {
			if on {
				suffix = " (持久开)"
			} else {
				suffix = " (持久关)"
			}
		}
		rows += "\n  " + info.ID + " [" + info.Type + "] " + info.State + suffix
	}
	return rows
}

// persistPlugin 持久化插件开关:写入 patch-runtime.yaml 并让全部 profile 引用(重启生效)。
func (h *Host) persistPlugin(id string, enabled bool) error {
	patched := install.RuntimePatch(h.pluginHome())
	if err := install.EnsurePatch(patched, install.Entry{ID: id, Enabled: enabled}); err != nil {
		return err
	}
	return install.EnsureProfileRef(h.pluginHome(), "patch-runtime.yaml")
}

// pluginHome 运行时数据根(GAH_HOME 恒设;空仅嵌入/单测 → TempDir,~/.gah 兜底已弃用)。
func (h *Host) pluginHome() string { return sdk.Home() }

func (h *Host) cmdSettings(args []string) (string, error) {
	var sessions sdk.SessionLog
	if err := h.c.Inject("ctx.sessions", &sessions); err != nil {
		return "", errString("ctx.sessions 未装配")
	}
	if len(args) < 2 || args[0] != "history" {
		return "", errString("/settings history N|off|unlimited")
	}
	var n int
	switch args[1] {
	case "off":
		n = -1
	case "unlimited":
		n = 0
	default:
		if _, err := fmt.Sscanf(args[1], "%d", &n); err != nil || n < 0 {
			return "", errString("/settings history N|off|unlimited")
		}
	}
	sessions.SetHistory(n)
	prefs.SetHistory(n) // 全局历史偏好(跨新会话记忆)
	return "/settings history -> " + args[1], nil
}
