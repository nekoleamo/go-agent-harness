// ctx.sheets 实现单测(P3-3d):读范围(文本口径/范围切片/越界/表名错误)与写出(新文件/拒绝覆盖/
// 非 xlsx/沙箱拒绝/临时文件不留残渣)。
//
// 读走的是**预览管道** —— 所以这里同时钉住"表格工具看到的数字与预览一致"这条口径。
package hostdocview

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

func newSheets(t *testing.T) (*Sheets, string) {
	t.Helper()
	s, dir := newSvc(t, Budget{})
	return &Sheets{s: s}, dir
}

// writeSample 用 ctx.sheets 写一份样表(读测试的输入也是我们自己的写出 —— 读写同源)。
func writeSample(t *testing.T, sh *Sheets, path string) {
	t.Helper()
	book := sdk.SheetBook{Sheets: []sdk.SheetData{{
		Name: "对账",
		Rows: [][]sdk.SheetCell{
			{{Text: "项目"}, {Text: "本期"}, {Text: "上期"}},
			{{Text: "收入"}, {Number: "1234567890123456789"}, {Number: "0.1234567890123456789"}},
			{{Text: "比例"}, {Number: "0.125", Format: "0.00%"}, {Number: "44927", Format: "yyyy-mm-dd"}},
		},
	}}}
	if err := sh.Write(context.Background(), path, book, false); err != nil {
		t.Fatal(err)
	}
}

func TestSheetsWriteThenReadRange(t *testing.T) {
	sh, dir := newSheets(t)
	path := filepath.Join(dir, "book.xlsx")
	writeSample(t, sh, path)

	got, err := sh.ReadRange(context.Background(), sdk.SheetRangeRequest{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if got.Sheet != "对账" || got.TotalRows != 3 {
		t.Fatalf("表名/行数: %+v", got)
	}
	// 文本口径:19 位数字与长小数逐字一致,百分比/日期按格式渲染
	if got.Cells[1][1] != "1234567890123456789" || got.Cells[1][2] != "0.1234567890123456789" {
		t.Fatalf("保真值读回不对: %+v", got.Cells)
	}
	if got.Cells[2][1] != "12.50%" || !strings.HasPrefix(got.Cells[2][2], "2023-01-01") {
		t.Fatalf("格式渲染不对: %+v", got.Cells)
	}

	// 范围切片(1-based 语义在调用方,这里是 0-based):取第 2 行起 1 行、第 2 列起 1 列
	part, err := sh.ReadRange(context.Background(), sdk.SheetRangeRequest{Path: path, Row: 1, Col: 1, Rows: 1, Cols: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(part.Cells) != 1 || len(part.Cells[0]) != 1 || part.Cells[0][0] != "1234567890123456789" {
		t.Fatalf("范围切片: %+v", part.Cells)
	}
	if !part.Truncated {
		t.Fatal("范围比总表小,应标 Truncated")
	}

	// 越界起点:空结果 + 不报错(那是"已经到底")
	past, err := sh.ReadRange(context.Background(), sdk.SheetRangeRequest{Path: path, Row: 99})
	if err != nil || len(past.Cells) != 0 {
		t.Fatalf("越界应为空: %+v %v", past, err)
	}

	// 表名不存在:显式报错并列出可选项
	if _, err := sh.ReadRange(context.Background(), sdk.SheetRangeRequest{Path: path, Sheet: "nope"}); err == nil ||
		!strings.Contains(err.Error(), "工作表不存在") {
		t.Fatalf("表名不存在应报错: %v", err)
	}
}

func TestSheetsWriteGuards(t *testing.T) {
	sh, dir := newSheets(t)
	book := sdk.SheetBook{Sheets: []sdk.SheetData{{Name: "s", Rows: [][]sdk.SheetCell{{{Text: "x"}}}}}}

	// 非 xlsx 扩展名
	if err := sh.Write(context.Background(), filepath.Join(dir, "a.csv"), book, false); err == nil {
		t.Fatal("非 xlsx 应拒绝")
	}
	// 空工作簿
	if err := sh.Write(context.Background(), filepath.Join(dir, "e.xlsx"), sdk.SheetBook{}, false); err == nil {
		t.Fatal("空工作簿应拒绝")
	}
	// 已存在 + overwrite=false:拒绝(不静默覆盖别人的报表)
	p := filepath.Join(dir, "dup.xlsx")
	if err := sh.Write(context.Background(), p, book, false); err != nil {
		t.Fatal(err)
	}
	if err := sh.Write(context.Background(), p, book, false); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("已存在应拒绝: %v", err)
	}
	if err := sh.Write(context.Background(), p, book, true); err != nil {
		t.Fatalf("overwrite=true 应放行: %v", err)
	}
	// 临时文件不留残渣
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".sheet-") {
			t.Fatalf("临时文件残留: %s", e.Name())
		}
	}
	// 非表格文件走 read_range:显式说"不是表格"
	txt := filepath.Join(dir, "a.md")
	if err := os.WriteFile(txt, []byte("# 标题\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := sh.ReadRange(context.Background(), sdk.SheetRangeRequest{Path: txt}); err == nil ||
		!strings.Contains(err.Error(), "不是表格文件") {
		t.Fatalf("非表格应报错: %v", err)
	}
}
