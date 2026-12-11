// 启动顺序陷阱的回归用例(2026-12-11 审查 high×2)。
//
// 缺陷形态:Start 里 Inject 不到 ctx.schedule 就判"定时计划已停用" —— 而装配顺序里
// host-schedule 完全可能排在 host-notices 之后(那时它还没启动,Inject 必然失败)。
// 结果是一条**用户可见的假告警**,说计划被停用了,而事实相反。
//
// **用例必须走真实插件**(Plugin.Start),不能把判据复制进测试:复制一份等于测自己
// 抄的那份逻辑(AGENTS.md 里"用例恒绿但什么也没测"的那个坑)。
package hostnotices

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/core/ctx"
	"github.com/nekoleamo/go-agent-harness/core/event"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

func testCtx(t *testing.T) sdk.Ctx {
	t.Helper()
	logger := slog.New(slog.DiscardHandler)
	return ctx.New(logger, event.New(logger))
}

// fakeRegistry 只实现 Snapshot(用例要控制"配置里启用了哪些插件")。
type fakeRegistry struct{ ids []string }

func (f fakeRegistry) StartOne(sdk.Ctx, string) error  { return nil }
func (f fakeRegistry) Dispose(string)                  {}
func (f fakeRegistry) Snapshot() []string              { return f.ids }
func (f fakeRegistry) BlockedByLoaded(string) []string { return nil }

// seedSchedule 造一个存量计划文件(自检的触发条件必须是 .yaml:那是计划的落盘后缀)。
func seedSchedule(t *testing.T) {
	t.Helper()
	t.Setenv("GAH_HOME", t.TempDir())
	dir := sdk.ScheduleDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nightly.yaml"), []byte("id: nightly\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// noticesOf 从容器里取真实服务并读一页提示。
func noticesOf(t *testing.T, c sdk.Ctx) []sdk.Notice {
	t.Helper()
	var svc sdk.NoticeService
	if err := c.Inject("ctx.notices", &svc); err != nil {
		t.Fatalf("ctx.notices 应可注入: %v", err)
	}
	return svc.List(0).Items
}

func hasDisabled(items []sdk.Notice) bool {
	for _, n := range items {
		if strings.Contains(n.Title, "停用") || strings.Contains(n.Body, "停用") {
			return true
		}
	}
	return false
}

// TestNoFalseAlarmWhenSchedulerEnabled host-schedule **启用但尚未启动**(排在后面)时:
// 读提示不该出现「已停用」—— 判据是"装配期已登记",与启动顺序无关。
//
// 反向验证(做过):去掉 schedCheck 里的 scheduledByRegistry 判断 ⇒ 本条红
// (走 Inject 兜底 → 失败 → 有存量计划 → 发假告警)。
func TestNoFalseAlarmWhenSchedulerEnabled(t *testing.T) {
	seedSchedule(t)
	c := testCtx(t)
	_ = c.Provide("system.registry", fakeRegistry{ids: []string{"host-notices", "host-schedule"}})
	dis, err := (&Plugin{}).Start(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dis()
	if items := noticesOf(t, c); hasDisabled(items) {
		t.Fatalf("host-schedule 只是还没启动,不该说它已停用: %+v", items)
	}
}

// TestAlarmWhenSchedulerReallyDisabled 配置里确实没有 host-schedule + 有存量计划 → 必须提示。
func TestAlarmWhenSchedulerReallyDisabled(t *testing.T) {
	seedSchedule(t)
	c := testCtx(t)
	_ = c.Provide("system.registry", fakeRegistry{ids: []string{"host-notices"}})
	dis, err := (&Plugin{}).Start(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dis()
	items := noticesOf(t, c)
	if !hasDisabled(items) {
		t.Fatalf("没有持有者且有存量计划时应提示: %+v", items)
	}
	// 只发一次:再读不重复刷屏
	if again := noticesOf(t, c); len(again) != len(items) {
		t.Fatalf("自检不该重复发提示: %d → %d", len(items), len(again))
	}
}

// TestNoAlarmWithoutFiles 没有存量计划 → 什么都不发(空环境不打扰)。
func TestNoAlarmWithoutFiles(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	c := testCtx(t)
	_ = c.Provide("system.registry", fakeRegistry{ids: []string{"host-notices"}})
	dis, err := (&Plugin{}).Start(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dis()
	if items := noticesOf(t, c); hasDisabled(items) {
		t.Fatalf("没有存量计划时不该提示: %+v", items)
	}
}

// TestCountScheduleMatchesLoader 计数判据必须与 host-schedule 的 loadPlans 一致:
// 点开头的 .yaml 不算(loadPlans 也跳过),否则提示里的"存量 N 条"与实际生效数不符。
func TestCountScheduleMatchesLoader(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	dir := sdk.ScheduleDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a.yaml", ".hidden.yaml", "b.json"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("id: x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := countScheduleFiles(dir); got != 1 {
		t.Fatalf("只该数 a.yaml(点开头的与 .json 都不算),得到 %d", got)
	}
	// 目录不存在 = 0(不是错误)
	if got := countScheduleFiles(filepath.Join(dir, "不存在")); got != 0 {
		t.Fatalf("没有目录应为 0: %d", got)
	}
}
