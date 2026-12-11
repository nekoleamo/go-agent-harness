// 表格三工具单测(P3-3d):参数解析、单元格引用、数字键映射、以及"服务未装配时只有三个文档工具"。
//
// 真正的读写语义在 host-docview 的 ctx.sheets 实现里(那边有用例);这里钉工具面的形状:
// 入参容错、错误文案可操作、注册面随依赖存在与否变化。
package tooldoc

import (
	"context"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// fakeSheets 记录调用并回固定结果的替身。
type fakeSheets struct {
	readReq  sdk.SheetRangeRequest
	writeTo  string
	written  sdk.SheetBook
	over     bool
	readErr  error
	writeErr error
}

func (f *fakeSheets) ReadRange(_ context.Context, req sdk.SheetRangeRequest) (*sdk.SheetRange, error) {
	f.readReq = req
	if f.readErr != nil {
		return nil, f.readErr
	}
	return &sdk.SheetRange{Sheet: "s", Cells: [][]string{{"a"}}, TotalRows: 1, TotalCols: 1}, nil
}

func (f *fakeSheets) Write(_ context.Context, path string, book sdk.SheetBook, overwrite bool) error {
	f.writeTo, f.written, f.over = path, book, overwrite
	return f.writeErr
}

// TestSheetReadRangeArgs 参数默认值与透传。
func TestSheetReadRangeArgs(t *testing.T) {
	f := &fakeSheets{}
	tl := &sheetTools{sheets: f}
	out, err := tl.readRange(context.Background(), `{"file_path":"a.xlsx","row":2,"rows":3}`)
	if err != nil {
		t.Fatal(err)
	}
	if f.readReq.Path != "a.xlsx" || f.readReq.Row != 2 || f.readReq.Rows != 3 {
		t.Fatalf("参数透传: %+v", f.readReq)
	}
	if out == nil {
		t.Fatal("应回结果")
	}
	// 缺 file_path:显式报错
	if _, err := tl.readRange(context.Background(), `{}`); err == nil || !strings.Contains(err.Error(), "缺少 file_path") {
		t.Fatalf("缺路径应报错: %v", err)
	}
	// 坏 JSON:带工具名
	if _, err := tl.readRange(context.Background(), `{`); err == nil || !strings.Contains(err.Error(), "sheet_read_range") {
		t.Fatalf("坏参数应带工具名: %v", err)
	}
}

// TestSheetWriteArgs 写参数:rows 形状、数字键映射、overwrite 透传。
func TestSheetWriteArgs(t *testing.T) {
	f := &fakeSheets{}
	tl := &sheetTools{sheets: f}
	raw := `{"file_path":"out.xlsx","overwrite":true,"sheets":[{"name":"对账",
		"rows":[[{"text":"项目"},{"number":"1234567890123456789"}],
		        [{"text":"比例"},{"number":"0.125","format":"0.00%"}]],
		"col_widths":{"1":18,"2":14},"row_heights":{"1":24},
		"freeze_row":1,"auto_filter":true}]}`
	out, err := tl.write(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if f.writeTo != "out.xlsx" || !f.over {
		t.Fatalf("路径/覆盖位: %q %v", f.writeTo, f.over)
	}
	sh := f.written.Sheets[0]
	if sh.Name != "对账" || len(sh.Rows) != 2 {
		t.Fatalf("表结构: %+v", sh)
	}
	if sh.Rows[0][1].Number != "1234567890123456789" || sh.Rows[1][1].Format != "0.00%" {
		t.Fatalf("单元格: %+v", sh.Rows)
	}
	if sh.ColWidths[1] != 18 || sh.RowHeights[1] != 24 || !sh.AutoFilter || sh.FreezeRow != 1 {
		t.Fatalf("表属性: %+v", sh)
	}
	if out == nil {
		t.Fatal("应回回执")
	}
	// 空 sheets / 缺 name:显式报错
	if _, err := tl.write(context.Background(), `{"file_path":"x.xlsx"}`); err == nil {
		t.Fatal("空 sheets 应报错")
	}
	if _, err := tl.write(context.Background(), `{"file_path":"x.xlsx","sheets":[{"rows":[]}]}`); err == nil {
		t.Fatal("缺 name 应报错")
	}
}

// TestSheetFormulaArgs 公式工具:单元格引用解析 + 公式去 '=' + 缓存值。
func TestSheetFormulaArgs(t *testing.T) {
	f := &fakeSheets{}
	tl := &sheetTools{sheets: f}
	raw := `{"file_path":"f.xlsx","sheet":"s","cell":"B3","formula":"=SUM(B1:B2)","cached":"3",
		"rows":[[{"text":"x"}]]}`
	out, err := tl.formula(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	sh := f.written.Sheets[0]
	if len(sh.Rows) < 3 {
		t.Fatalf("应补足到第 3 行: %+v", sh.Rows)
	}
	cell := sh.Rows[2][1]
	if cell.Formula != "SUM(B1:B2)" || cell.Cached != "3" {
		t.Fatalf("公式/缓存值: %+v", cell)
	}
	if out == nil {
		t.Fatal("应回回执")
	}
	// 缺缓存值:回执要说明"打开时重算"
	if out, err := tl.formula(context.Background(), `{"file_path":"f.xlsx","sheet":"s","cell":"A1","formula":"1+1"}`); err != nil {
		t.Fatal(err)
	} else if m, ok := out.(map[string]any); !ok || m["note"] == nil {
		t.Fatalf("无缓存值应提示: %+v", out)
	}
	// 坏引用/缺参
	for _, bad := range []string{
		`{"file_path":"f.xlsx","sheet":"s","cell":"B","formula":"1+1"}`,
		`{"file_path":"f.xlsx","sheet":"s","cell":"2","formula":"1+1"}`,
		`{"file_path":"f.xlsx","sheet":"s","cell":"B2"}`,
		`{"file_path":"f.xlsx","formula":"1+1","cell":"B2"}`,
	} {
		if _, err := tl.formula(context.Background(), bad); err == nil {
			t.Fatalf("应报错: %s", bad)
		}
	}
}

// TestParseCellRef 引用解析:多字母列、错误形态。
func TestParseCellRef(t *testing.T) {
	for _, c := range []struct {
		in   string
		r, q int
	}{{"A1", 0, 0}, {"B2", 1, 1}, {"AA10", 9, 26}, {"ab3", 2, 27}} {
		r, q, err := parseCellRef(c.in)
		if err != nil || r != c.r || q != c.q {
			t.Fatalf("%s → %d,%d %v(期望 %d,%d)", c.in, r, q, err, c.r, c.q)
		}
	}
	for _, bad := range []string{"", "1A", "A", "1", "A0", "A-1"} {
		if _, _, err := parseCellRef(bad); err == nil {
			t.Fatalf("%q 应被拒绝", bad)
		}
	}
}

// TestSheetToolsOptional 未装配 ctx.sheets 时:只有三个文档工具(能力不存在 ≠ 静默降级);
// 装配了则多出三个表格工具。
func TestSheetToolsOptional(t *testing.T) {
	ctxEnv, tools := newEnv(t, nil)
	_ = ctxEnv
	names := map[string]bool{}
	for _, d := range tools.List() {
		names[d.Name] = true
	}
	for _, want := range []string{"read_document", "doc_open", "doc_list"} {
		if !names[want] {
			t.Fatalf("缺文档工具 %s: %v", want, names)
		}
	}
	if names["sheet_write"] {
		t.Fatalf("未装配 ctx.sheets 时不该注册表格工具: %v", names)
	}

	// 装上 ctx.sheets:三个表格工具出现在注册面
	ctxEnv2, tools2 := newEnv(t, nil)
	ctxEnv2.svc["ctx.sheets"] = &fakeSheets{}
	// 重新 Start 一次(Provide 覆盖)
	if _, err := (&Plugin{}).Start(ctxEnv2, &sdk.Manifest{ID: "tool-doc"}); err != nil {
		t.Fatal(err)
	}
	names2 := map[string]bool{}
	for _, d := range tools2.List() {
		names2[d.Name] = true
	}
	for _, want := range []string{"sheet_read_range", "sheet_write", "sheet_formula"} {
		if !names2[want] {
			t.Fatalf("装配 ctx.sheets 后应有 %s: %v", want, names2)
		}
	}
}
