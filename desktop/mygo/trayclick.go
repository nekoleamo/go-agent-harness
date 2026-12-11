// trayclick:托盘左键的单击/双击分流。
//
// 为什么必须自己在 Go 侧折:mygo 的托盘菜单一旦**挂到托盘原生控件上**(macOS 的
// NSStatusItem.menu、Windows 的 Shell_NotifyIcon 右键菜单),macOS 就把点击全交给
// 菜单跟踪,button 的 action 不再触发 ⇒ OnClick 永远收不到,双击无从谈起。所以平时
// 不挂原生菜单,点击一律回到 OnClick:
//   - 双击(窗口内两次点击)→ 显示/隐藏主窗口;
//   - 单击 → 等双击窗口过去再自己弹菜单(代价:弹菜单慢一个窗口,约 260ms)。
//
// **适用范围(2026-12-11 核实)**:这套分流只对 macOS / Windows 成立。Linux 的 mygo
// (0.10.0)把 PopUpMenu 实现成空壳(internal/linux/menu.go),右键没有回调、单击靠
// AppIndicator 自己弹菜单 —— 前提是原生菜单常挂。Linux 自 2026-11-20 起已退出发行矩阵
// (README:12),这里**不为它分叉**;将来若恢复 Linux 支持,先按 runtime.GOOS 在
// popTrayMenuOn 里分叉(不 defer SetMenu(nil),让 AppIndicator 单击自弹),别再踩一轮。
package main

import (
	"sync"
	"time"

	"github.com/egoist/mygo"
)

// trayDoubleTapWindow 双击判定窗口,同时也是单击弹菜单的延迟。
// 260ms:macOS / Windows 的系统双击间隔默认都在 500ms 以内,单击弹菜单的迟滞又要
// 短到不被察觉 —— 这个值就是这两件事之间的唯一折中。
const trayDoubleTapWindow = 260 * time.Millisecond

// trayClickTracker 把托盘左键点击折成「单击」与「双击」。
// tap 返回值是判定的权威(双击当场返回 true);单击要等判定窗口用完才回调 onSingle。
type trayClickTracker struct {
	window   time.Duration
	onSingle func()

	mu    sync.Mutex
	last  time.Time
	armed bool
	timer *time.Timer
}

// tap 记一次点击(now 由调用方给,便于单测构造时间),返回它是否构成双击。
func (t *trayClickTracker) tap(now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.armed && now.Sub(t.last) <= t.window {
		t.armed = false
		if t.timer != nil {
			t.timer.Stop()
			t.timer = nil
		}
		return true
	}
	t.armed = true
	t.last = now
	if t.timer != nil {
		t.timer.Stop()
	}
	t.timer = time.AfterFunc(t.window, t.fireSingle)
	return false
}

// fireSingle 判定窗口到期:这一次点击只算单击。
func (t *trayClickTracker) fireSingle() {
	t.mu.Lock()
	t.armed = false
	t.timer = nil
	t.mu.Unlock()
	if t.onSingle != nil {
		t.onSingle()
	}
}

// trayMenuHost 弹菜单只需要这两个动作(*mygo.Tray 满足;单测注入记录器)。
type trayMenuHost interface {
	SetMenu(*mygo.Menu)
	PopUpMenu()
}

// popTrayMenuOn 弹托盘菜单:弹之前临时挂上、弹完立刻摘掉。
//
// 两步都不能省:mygo 的 Tray.PopUpMenu 只认「挂上去的那份菜单」(它读内部字段),
// 而挂着的菜单会让下一次点击被 macOS 吃掉、双击再次失灵 —— 所以 defer 摘掉是这条
// 交互成立的前提,不是收尾细节。菜单跟踪是同步的,返回时用户已经选完了。
//
// 仅对 macOS / Windows 成立:Linux 的 AppIndicator 上 PopUpMenu 是空实现,
// 单击靠「常挂菜单」由系统自己弹 —— 「弹完即摘」在那里等于永远弹不出来。
// Linux 自 2026-11-20 起已退出发行矩阵;将来恢复支持需按 GOOS 分叉。
func popTrayMenuOn(host trayMenuHost, menu *mygo.Menu) {
	if host == nil || menu == nil {
		return
	}
	host.SetMenu(menu)
	defer host.SetMenu(nil)
	host.PopUpMenu()
}

// popTrayMenu 壳侧入口(托盘不可用时什么也不做)。
func (s *shell) popTrayMenu() {
	if s.tray == nil || s.trayMenu == nil {
		return
	}
	popTrayMenuOn(s.tray, s.trayMenu)
}

// onTrayLeftClick 托盘左键:双击切窗口,单击走延迟弹菜单。
func (s *shell) onTrayLeftClick() {
	if s.click == nil {
		s.popTrayMenu() // 没装追踪器(不该发生):退化成单击弹菜单
		return
	}
	if s.click.tap(time.Now()) {
		shellLogf("托盘: 左键双击 → 切换主窗口")
		s.toggleMainWindow()
	}
}

// toggleMainWindow 显示/隐藏主窗口(托盘双击):可见就收起,不可见就召回。
func (s *shell) toggleMainWindow() {
	if s.window == nil {
		return
	}
	if s.window.IsVisible() {
		s.window.Hide()
		shellLogf("主窗口已隐藏(托盘双击)")
		return
	}
	s.focus()
}
