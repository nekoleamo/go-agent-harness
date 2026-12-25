// 财务对账端到端(P3-3f/3g):领域包里的 **starlark 配方** 跑通「读两表 → 对位 → 出差异表」,
// 结果与**已知差异集**完全一致,且同一输入两次运行逐字节相同。
//
// 为什么 opt-in(默认跳过):它跑的是"真实配方 + 真实写出",属于**保真测试** —— 会写文件、
// 耗时以秒计。日常 `go test ./...` 不该被它拖慢;要验收时:
//
//	GAH_E2E_RECONCILE=1 go test ./tests -run TestReconcileRecipe -v
//
// 这条用例同时是「L2/L3 分层」的判据:配方全程零 Go 代码改动 —— 换一份表就能跑。
package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/core/ctx"
	"github.com/nekoleamo/go-agent-harness/core/event"
	"github.com/nekoleamo/go-agent-harness/internal/embed"
	hostdocview "github.com/nekoleamo/go-agent-harness/plugins/host/host-docview"
	"github.com/nekoleamo/go-agent-harness/plugins/host/host-tools"
	toolworkflow "github.com/nekoleamo/go-agent-harness/plugins/tool/tool-workflow"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// reconcileEnv 装最小的表格环境:host-tools + host-docview + tool-workflow。
func reconcileEnv(t *testing.T) (sdk.Ctx, sdk.ToolRegistry) {
	t.Helper()
	t.Setenv("GAH_HOME", retryHome(t))
	logger := slog.New(slog.DiscardHandler)
	c := ctx.New(logger, event.New(logger))
	if _, err := (&hosttools.Plugin{}).Start(c, &sdk.Manifest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := (&hostdocview.Plugin{}).Start(c, &sdk.Manifest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := (&toolworkflow.Plugin{}).Start(c, &sdk.Manifest{}); err != nil {
		t.Fatal(err)
	}
	var tools sdk.ToolRegistry
	if err := c.Inject("ctx.tools", &tools); err != nil {
		t.Fatal(err)
	}
	return c, tools
}

// writeSampleBook 造一张脱敏对账表(收入/成本/广告|差旅)。数字走字符串,**不经浮点**。
func writeSampleBook(t *testing.T, c sdk.Ctx, path string, rows [][2]string) {
	t.Helper()
	var sheets sdk.SheetsService
	if err := c.Inject("ctx.sheets", &sheets); err != nil {
		t.Fatal(err)
	}
	book := sdk.SheetBook{Sheets: []sdk.SheetData{{Name: "对账", Rows: [][]sdk.SheetCell{
		{{Text: "项目"}, {Text: "金额"}},
	}}}}
	for _, r := range rows {
		book.Sheets[0].Rows = append(book.Sheets[0].Rows, []sdk.SheetCell{{Text: r[0]}, {Number: r[1]}})
	}
	if err := sheets.Write(context.Background(), path, book, true); err != nil {
		t.Fatal(err)
	}
}

// readDiffRows 把生成的差异表读回来(文本口径)。
func readDiffRows(t *testing.T, c sdk.Ctx, path string) [][]string {
	t.Helper()
	var sheets sdk.SheetsService
	if err := c.Inject("ctx.sheets", &sheets); err != nil {
		t.Fatal(err)
	}
	res, err := sheets.ReadRange(context.Background(), sdk.SheetRangeRequest{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	return res.Cells
}

// TestReconcileRecipe 配方跑出的差异行 == 已知差异集;两次运行逐字节一致。
func TestReconcileRecipe(t *testing.T) {
	if os.Getenv("GAH_E2E_RECONCILE") != "1" {
		t.Skip("opt-in 保真测试:GAH_E2E_RECONCILE=1 时运行")
	}
	c, tools := reconcileEnv(t)
	dir := t.TempDir()
	cur := filepath.Join(dir, "本期.xlsx")
	prev := filepath.Join(dir, "上期.xlsx")
	out := filepath.Join(dir, "差异.xlsx")

	// 已知差异集:收入 1234.50-1200=34.5;广告只在"本期";差旅只在"上期";成本相同(不进差异表)
	writeSampleBook(t, c, cur, [][2]string{{"收入", "1234.50"}, {"成本", "100"}, {"广告", "20"}})
	writeSampleBook(t, c, prev, [][2]string{{"收入", "1200"}, {"成本", "100"}, {"差旅", "30"}})

	recipeRaw, err := embed.Seed.ReadFile("seed/roles/finance/recipes/tie-out.star")
	if err != nil {
		t.Fatal(err)
	}
	script := string(recipeRaw)
	script = strings.Replace(script, `path_a = "本期.xlsx"`, `path_a = "`+cur+`"`, 1)
	script = strings.Replace(script, `path_b = "上期.xlsx"`, `path_b = "`+prev+`"`, 1)
	script = strings.Replace(script, `path_out = "差异.xlsx"`, `path_out = "`+out+`"`, 1)

	runRecipe := func() {
		t.Helper()
		res, err := tools.Execute(context.Background(), "workflow", mustJSON(t, map[string]any{"script": script}))
		if err != nil || res.Error != "" {
			t.Fatalf("配方执行失败: %v %+v", err, res)
		}
	}
	runRecipe()
	first, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	rows := readDiffRows(t, c, out)
	if len(rows) < 2 {
		t.Fatalf("差异表应有表头 + 数据行: %+v", rows)
	}
	// 表头
	if rows[0][0] != "项目" || rows[0][3] != "差额" {
		t.Fatalf("表头: %+v", rows[0])
	}
	body := rows[1:]
	// 逐行核对:收入 34.5 / 广告(只在 本期)/ 差旅(只在 上期);成本相同不出现
	var hasIncome, hasAd, hasTravel, hasCost bool
	for _, r := range body {
		switch r[0] {
		case "收入":
			hasIncome = true
			if r[3] != "34.5" {
				t.Fatalf("收入差额应为 34.5,got %+v", r)
			}
		case "广告":
			hasAd = true
			if !strings.Contains(r[1], "只在") {
				t.Fatalf("广告应标为只在一边: %+v", r)
			}
		case "差旅":
			hasTravel = true
			if !strings.Contains(r[1], "只在") {
				t.Fatalf("差旅应标为只在一边: %+v", r)
			}
		case "成本":
			hasCost = true
		}
	}
	if !hasIncome || !hasAd || !hasTravel {
		t.Fatalf("差异行缺失(收入/广告/差旅): %+v", body)
	}
	if hasCost {
		t.Fatalf("相同行不该进差异表: %+v", body)
	}

	// 确定性:同一输入再跑一次,输出文件逐字节一致
	runRecipe()
	second, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("同一输入两次运行输出不一致(配方或写出不确定)")
	}
}

// mustJSON 小工具:参数走 JSON(工具面统一形态)。
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestReconcileGenerate 生成脱敏对账样本(两表 + 已知差异集)到 $GAH_SAMPLE_OUT。
//
// 由 scripts/gen-reconcile-sample.sh 驱动;真实业务文件不入库 —— 样本由**代码确定性生成**,
// 谁都能重放(而不是把一个来路不明的 xlsx 提交进仓库)。
func TestReconcileGenerate(t *testing.T) {
	out := os.Getenv("GAH_SAMPLE_OUT")
	if out == "" {
		t.Skip("生成器模式:GAH_SAMPLE_OUT=<目录> 时写入样本")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	c, _ := reconcileEnv(t)
	cur := filepath.Join(out, "本期.xlsx")
	prev := filepath.Join(out, "上期.xlsx")
	writeSampleBook(t, c, cur, [][2]string{{"收入", "1234.50"}, {"成本", "100"}, {"广告", "20"}})
	writeSampleBook(t, c, prev, [][2]string{{"收入", "1200"}, {"成本", "100"}, {"差旅", "30"}})
	expect := "收入\t1234.50\t1200\t34.5\n广告\t20\t\t(只在 本期)\n差旅\t\t30\t(只在 上期)\n成本 两表相同, 不出现\n"
	if err := os.WriteFile(filepath.Join(out, "期望差异.txt"), []byte(expect), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("已生成:%s:%s(期望差异见 期望差异.txt)", cur, prev)
}
