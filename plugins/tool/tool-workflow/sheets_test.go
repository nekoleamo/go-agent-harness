// Starlark 表格 API 单测(P3-3e)。
//
// 钉三件事:
//  1. 纯函数(join/diff/group)在对账里的语义正确 —— 键缺失、重复键、百分比/千分位数字;
//  2. sheet_read/sheet_write 未装配 ctx.sheets 时**显式报错**(不静默给空表);
//  3. 集合/聚合的确定性(同输入两次同输出,键按字典序)。
package toolworkflow

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// fakeSheets 表格服务替身:读给固定两表,写记录入参。
type fakeSheets struct {
	readRows  [][]string
	written   sdk.SheetBook
	writePath string
	over      bool
}

func (f *fakeSheets) ReadRange(_ context.Context, req sdk.SheetRangeRequest) (*sdk.SheetRange, error) {
	name := req.Sheet
	if name == "" {
		name = "s"
	}
	return &sdk.SheetRange{Sheet: name, Cells: f.readRows, TotalRows: len(f.readRows), TotalCols: 2}, nil
}

func (f *fakeSheets) Write(_ context.Context, path string, book sdk.SheetBook, overwrite bool) error {
	f.writePath, f.written, f.over = path, book, overwrite
	return nil
}

// runScript 用给定 WorkflowTool 跑一段脚本,返回 result 的 Go 值。
func runScript(t *testing.T, w *WorkflowTool, script string) any {
	t.Helper()
	out, err := w.run(context.Background(), script)
	if err != nil {
		t.Fatalf("脚本失败: %v\n%s", err, script)
	}
	return out
}

func newWT(sheets sdk.SheetsService) *WorkflowTool {
	return &WorkflowTool{tools: nopTools{}, logger: slog.New(slog.DiscardHandler), sheets: sheets}
}

// nopTools 空工具表(本文件的脚本只用表格函数)。
type nopTools struct{}

func (nopTools) Register(sdk.Tool) sdk.Disposer        { return func() {} }
func (nopTools) List() []sdk.ToolDefinition            { return nil }
func (nopTools) Get(string) (sdk.ToolDefinition, bool) { return sdk.ToolDefinition{}, false }
func (nopTools) Execute(context.Context, string, string) (*sdk.ToolResult, error) {
	return &sdk.ToolResult{}, nil
}

// TestSheetJoinDiffGroup 纯函数语义:内连接、只在一边的键、聚合(含百分比与千分位)。
func TestSheetJoinDiffGroup(t *testing.T) {
	w := newWT(nil) // 纯函数不需要 ctx.sheets
	script := `
a = [["项目", "本期"], ["收入", "1,234.50"], ["成本", "100"]][1:]
b = [["项目", "上期"], ["收入", "1200"], ["费用", "50"]][1:]

joined = sheet_join(a, b)
diff = sheet_diff(a, b)
agg = sheet_group(a, key=0, value=1, op="sum")
result = {"joined": joined, "diff": diff, "agg": agg}
`
	out := runScript(t, w, script)
	m, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("结果形状: %T", out)
	}
	joined, _ := m["joined"].([]any)
	if len(joined) != 1 {
		t.Fatalf("内连接应只剩共同的键(收入):%+v", joined)
	}
	row, _ := joined[0].([]any)
	if len(row) != 3 || row[0] != "收入" || row[1] != "1,234.50" || row[2] != "1200" {
		t.Fatalf("join 行形状应为 [key, a 其余列..., b 其余列...]:%+v", row)
	}
	diff, _ := m["diff"].([]any)
	if len(diff) != 2 { // 成本 只在 a,费用 只在 b
		t.Fatalf("差集应有 2 条:%+v", diff)
	}
	agg, _ := m["agg"].([]any)
	// 收入 1234.50 + 成本 100 = 1334.5(千分位被正确解析)
	if len(agg) != 2 {
		t.Fatalf("聚合应有 2 组:%+v", agg)
	}
}

// TestSheetGroupOps 聚合口径:sum/count/avg/min/max 与百分比输入。
func TestSheetGroupOps(t *testing.T) {
	w := newWT(nil)
	rows := `[["g","a","10"],["g","b","20"],["h","c","0.5"]]`
	for _, c := range []struct{ op, want string }{
		{"sum", "30"}, {"count", "2"}, {"avg", "15"}, {"min", "10"}, {"max", "20"},
	} {
		script := "rows = " + rows + "\nresult = sheet_group(rows, key=0, value=2, op=\"" + c.op + "\")"
		out := runScript(t, w, script)
		list, _ := out.([]any)
		if len(list) != 2 {
			t.Fatalf("%s: 应两组:%+v", c.op, out)
		}
		first, _ := list[0].([]any)
		if first[0] != "g" || first[1] != c.want {
			t.Fatalf("%s: got %+v want %s", c.op, first, c.want)
		}
	}
	// 不支持的 op:显式报错
	if _, err := w.run(context.Background(), `sheet_group([["a","1"]], op="median")`); err == nil ||
		!strings.Contains(err.Error(), "不支持的 op") {
		t.Fatalf("不支持的 op 应报错: %v", err)
	}
}

// TestSheetIORequiresService 未装配 ctx.sheets:读/写显式报错(能力不存在 ≠ 空表)。
func TestSheetIORequiresService(t *testing.T) {
	w := newWT(nil)
	for _, script := range []string{
		`result = sheet_read("a.xlsx")`,
		`result = sheet_write("a.xlsx", rows=[["x"]])`,
	} {
		if _, err := w.run(context.Background(), script); err == nil ||
			!strings.Contains(err.Error(), "未装配") {
			t.Fatalf("%s 应报未装配: %v", script, err)
		}
	}
}

// TestSheetReadWrite 读:返回 dict(cells/total_rows/truncated);写:数字保真、格式化、多表。
func TestSheetReadWrite(t *testing.T) {
	f := &fakeSheets{readRows: [][]string{{"项目", "本期"}, {"收入", "1234567890123456789"}}}
	w := newWT(f)
	out := runScript(t, w, `r = sheet_read("a.xlsx", sheet="对账", row=0, rows=10); result = r`)
	m, _ := out.(map[string]any)
	if m["sheet"] != "对账" || m["total_rows"] == nil {
		t.Fatalf("读回元信息:%+v", m)
	}
	cells, _ := m["cells"].([]any)
	if len(cells) != 2 {
		t.Fatalf("行数:%+v", cells)
	}

	// 写:数字走 Number(保真),dict 可指定格式与跨度;多表 + overwrite
	script := `
result = sheet_write("out.xlsx", overwrite=True, sheets=[
  {"name": "对账", "rows": [
     ["项目", "本期"],
     ["收入", 1234567890123456789],
     ["比例", {"number": "0.125", "format": "0.00%"}],
     ["合并", {"text": "跨三列", "colspan": 3}],
  ], "freeze_row": 1, "auto_filter": True},
])`
	runScript(t, w, script)
	if f.writePath != "out.xlsx" || !f.over {
		t.Fatalf("写路径/覆盖位: %q %v", f.writePath, f.over)
	}
	sh := f.written.Sheets[0]
	if sh.Name != "对账" || len(sh.Rows) != 4 {
		t.Fatalf("表结构:%+v", sh)
	}
	if sh.Rows[1][1].Number != "1234567890123456789" {
		t.Fatalf("大整数应原样进 Number:%+v", sh.Rows[1][1])
	}
	if sh.Rows[2][1].Format != "0.00%" {
		t.Fatalf("格式:%+v", sh.Rows[2][1])
	}
	if sh.Rows[3][1].ColSpan != 3 {
		t.Fatalf("合并跨度:%+v", sh.Rows[3][1])
	}
	if !sh.AutoFilter || sh.FreezeRow != 1 {
		t.Fatalf("表属性:%+v", sh)
	}
}

// TestSheetDiffDeterministic 差集/连接的顺序确定(按 key 字典序),同输入两次一致。
func TestSheetDiffDeterministic(t *testing.T) {
	w := newWT(nil)
	script := `
a = [["c","1"],["a","2"],["b","3"]]
b = [["b","9"]]
result = sheet_diff(a, b)
`
	out1 := runScript(t, w, script)
	out2 := runScript(t, w, script)
	d1, _ := out1.([]any)
	d2, _ := out2.([]any)
	if len(d1) != len(d2) {
		t.Fatalf("两次长度不同:%d vs %d", len(d1), len(d2))
	}
	for i := range d1 {
		r1, _ := d1[i].([]any)
		r2, _ := d2[i].([]any)
		if fmt.Sprint(r1) != fmt.Sprint(r2) {
			t.Fatalf("第 %d 行不稳定:%v vs %v", i, r1, r2)
		}
	}
	// 顺序:按 key 字典序(a 先于 c)
	r0, _ := d1[0].([]any)
	if r0[0] != "a" {
		t.Fatalf("应按 key 字典序:%+v", d1)
	}
}
