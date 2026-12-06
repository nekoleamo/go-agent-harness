// trayclick 单测:单击要等双击窗口、双击不再弹菜单、弹菜单的挂-弹-摘三步。
package main

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
)

// 判定窗口取小值:native 托盘的双击间隔是 500ms,但这里只验判定逻辑,不必真等那么久。
const testDoubleTapWindow = 30 * time.Millisecond

// waitWindow 等判定窗口过去(留足余量,不依赖机器速度的精确边界)。
func waitWindow(t *testing.T, w time.Duration) {
	t.Helper()
	time.Sleep(w + 100*time.Millisecond)
}

// 单击:窗口内不弹菜单(要等双击判定),窗口过后弹且只弹一次。
func TestTrayClickSingleFiresMenuAfterWindow(t *testing.T) {
	var singles atomic.Int32
	tr := &trayClickTracker{window: testDoubleTapWindow, onSingle: func() { singles.Add(1) }}

	if tr.tap(time.Now()) {
		t.Fatal("第一次点击就被当成双击")
	}
	if n := singles.Load(); n != 0 {
		t.Fatalf("判定窗口内就弹了菜单(%d 次):只要还在等双击,单击回调不该跑", n)
	}
	waitWindow(t, testDoubleTapWindow)
	if n := singles.Load(); n != 1 {
		t.Fatalf("窗口过后单击回调 %d 次,期望 1 次", n)
	}
}

// 双击:第二次点击当场判定,并且**不**再弹菜单(否则连点的第一下已经开了菜单)。
func TestTrayClickDoubleSwallowsMenu(t *testing.T) {
	var singles atomic.Int32
	tr := &trayClickTracker{window: testDoubleTapWindow, onSingle: func() { singles.Add(1) }}

	now := time.Now()
	if tr.tap(now) {
		t.Fatal("第一次点击就被当成双击")
	}
	if !tr.tap(now.Add(testDoubleTapWindow / 2)) {
		t.Fatal("窗口内的第二次点击没被认成双击")
	}
	waitWindow(t, testDoubleTapWindow)
	if n := singles.Load(); n != 0 {
		t.Fatalf("双击之后还弹了 %d 次菜单,期望 0 次", n)
	}
}

// 两次点击隔得比窗口还远:各算一次单击,菜单弹两次(顺序点击不该被吞)。
func TestTrayClickSlowerThanWindowIsTwoSingles(t *testing.T) {
	var singles atomic.Int32
	tr := &trayClickTracker{window: testDoubleTapWindow, onSingle: func() { singles.Add(1) }}

	now := time.Now()
	if tr.tap(now) {
		t.Fatal("第一次点击就被当成双击")
	}
	waitWindow(t, testDoubleTapWindow)
	if tr.tap(now.Add(testDoubleTapWindow + 100*time.Millisecond)) {
		t.Fatal("间隔超过窗口的两次点击被误判成双击")
	}
	waitWindow(t, testDoubleTapWindow)
	if n := singles.Load(); n != 2 {
		t.Fatalf("两次单击共 %d 次菜单,期望 2 次", n)
	}
}

// fakeMenuHost 记录 SetMenu/PopUpMenu 的调用顺序与最后挂上的菜单。
type fakeMenuHost struct {
	calls []string
	menu  *mygo.Menu
}

func (f *fakeMenuHost) SetMenu(m *mygo.Menu) {
	f.calls = append(f.calls, "set")
	f.menu = m
}

func (f *fakeMenuHost) PopUpMenu() { f.calls = append(f.calls, "popup") }

// 弹菜单的三步顺序:挂上 → 弹(同步跟踪到关闭)→ 摘掉。
// 摘掉那步是双击能继续工作的前提:菜单一旦留在托盘上,macOS 会把下一次点击交给
// 菜单,OnClick 就再也不触发了。
func TestPopTrayMenuAttachesThenDetaches(t *testing.T) {
	menu := mygo.NewMenu([]*mygo.MenuItem{{Label: "打开 gah"}})
	host := &fakeMenuHost{}

	popTrayMenuOn(host, menu)

	want := []string{"set", "popup", "set"}
	if len(host.calls) != len(want) {
		t.Fatalf("调用序列 %v,期望 %v", host.calls, want)
	}
	for i := range want {
		if host.calls[i] != want[i] {
			t.Fatalf("调用序列 %v,期望 %v", host.calls, want)
		}
	}
	if host.menu != nil {
		t.Fatal("弹完菜单还挂在托盘上:下一次点击会回到菜单跟踪,双击失灵")
	}
}

// 空菜单/没有托盘时不该去碰宿主(避免一次误调用把原生菜单设成 nil 之外的东西)。
func TestPopTrayMenuIgnoresMissingParts(t *testing.T) {
	host := &fakeMenuHost{}
	popTrayMenuOn(host, nil)
	popTrayMenuOn(nil, mygo.NewMenu(nil))
	if len(host.calls) != 0 {
		t.Fatalf("缺菜单/缺宿主时仍调用了宿主: %v", host.calls)
	}
}
