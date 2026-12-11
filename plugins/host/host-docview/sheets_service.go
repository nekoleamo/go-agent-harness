// sheets_service.go:ctx.sheets 的实现(P3-3d)—— 在 host-docview 里。
//
// 为什么放在这个插件:它已经握着两件东西 —— OOXML 容器读写(internal/ooxml)与预览管道
// (提取器 + 预算 + 资产)。表格读写的"读"就是预览的表格块,"写"就是容器写出;
// 另起一个插件只会把这两条链路再复制一遍。
//
// 读走 s.Preview 而不是直接调 OOXML:预览管道已经把"数字保真 / 日期与百分比渲染 / 合并单元格 /
// 空行折叠 / 预算截断"做完并有用例钉住。表格工具再写一份读取逻辑,就等于把那些口径复制两份
// —— 迟早出现"预览里是 12.50%、工具里是 0.125"这种分裂。
package hostdocview

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	ooxmlpkg "github.com/nekoleamo/go-agent-harness/internal/ooxml"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// Sheets 表格读写实现(提供给 ctx.sheets)。
type Sheets struct{ s *Service }

// ReadRange 按范围读单元格(文本口径)。
//
// 实现要点:
//   - 先 Preview 一次(带缓存),再按 sheet 名把块切成「表名 → 表格块」;
//   - 范围按 0-based 行列切片,越界给空(不报错);
//   - Truncated 汇总来源:预览预算截断(Truncated 字段)与本次范围截断。
func (sh *Sheets) ReadRange(ctx context.Context, req sdk.SheetRangeRequest) (*sdk.SheetRange, error) {
	if req.Path == "" {
		return nil, fmt.Errorf("sheet_read_range: 缺 path")
	}
	if req.Row < 0 || req.Col < 0 {
		return nil, fmt.Errorf("sheet_read_range: row/col 不能为负(0-based)")
	}
	view, err := sh.s.Preview(ctx, sdk.DocRequest{Path: req.Path})
	if err != nil {
		return nil, err
	}
	if view.Format != sdk.DocFormatXLSX {
		return nil, fmt.Errorf("不是表格文件(%s):sheet_read_range 只读 .xlsx/.xlsm", view.Format)
	}
	tables := sheetTables(view)
	want := req.Sheet
	name := ""
	var rows [][]sdk.DocCell
	if want == "" {
		// 空 = 第一张(与 Excel 打开时的默认视图一致)
		if len(tables) > 0 {
			name = tables[0].name
			rows = tables[0].rows
		}
	} else {
		for _, t := range tables {
			if t.name == want {
				name, rows = t.name, t.rows
				break
			}
		}
		if name == "" {
			names := make([]string, 0, len(tables))
			for _, t := range tables {
				names = append(names, t.name)
			}
			return nil, fmt.Errorf("工作表不存在: %q(有 %v)", want, names)
		}
	}
	totalRows, totalCols := len(rows), 0
	for _, r := range rows {
		if len(r) > totalCols {
			totalCols = len(r)
		}
	}
	endRow := totalRows
	if req.Rows > 0 && req.Row+req.Rows < endRow {
		endRow = req.Row + req.Rows
	}
	endCol := totalCols
	if req.Cols > 0 && req.Col+req.Cols < endCol {
		endCol = req.Col + req.Cols
	}
	out := &sdk.SheetRange{
		Sheet: name, Row: req.Row, Col: req.Col,
		TotalRows: totalRows, TotalCols: totalCols,
		Warnings: append([]string(nil), view.Warnings...),
	}
	if req.Row < totalRows {
		for i := req.Row; i < endRow; i++ {
			line := make([]string, 0, endCol-req.Col)
			for j := req.Col; j < endCol; j++ {
				if j < len(rows[i]) {
					line = append(line, rows[i][j].Text)
				} else {
					line = append(line, "")
				}
			}
			out.Cells = append(out.Cells, line)
		}
	}
	if len(view.Truncated) > 0 || endRow < totalRows || endCol < totalCols {
		out.Truncated = true
	}
	if out.Cells == nil {
		out.Cells = [][]string{}
	}
	return out, nil
}

// Write 写出工作簿(新文件或显式 overwrite)。
//
// 为什么拒绝"改写已有工作簿":我们的写出子集只有 字符串/数值/公式/数字格式/列宽行高/合并/
// 冻结/筛选 —— 拿它覆盖一份带图表、条件格式、数据验证的真实报表,结果是"看起来写成功了、
// 打开少了半张表"。要改真实报表应当由用户用 Excel 改;我们先把子集补齐再说。
func (sh *Sheets) Write(ctx context.Context, path string, book sdk.SheetBook, overwrite bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if path == "" {
		return fmt.Errorf("sheet_write: 缺 path")
	}
	ext := filepath.Ext(path)
	if ext != ".xlsx" && ext != ".xlsm" {
		return fmt.Errorf("sheet_write 只写 .xlsx 文件(得到 %q)", ext)
	}
	if !overwrite {
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("文件已存在:%s(要覆盖请显式 overwrite=true;不会静默覆盖已有报表)", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("检查目标文件失败: %w", err)
		}
	}
	if len(book.Sheets) == 0 {
		return fmt.Errorf("sheet_write: 至少给一张工作表")
	}
	// 沙箱:写盘与其它写工具同一道闸(workspace-write 限工作区内;未装配沙箱则不限)。
	if sh.s.sb != nil {
		if err := sh.s.sb.ValidatePath(path); err != nil {
			return fmt.Errorf("sheet_write 被沙箱拒绝: %w", err)
		}
	}
	// 先写临时文件再 rename:半成品不会留在目标路径上(与角色/备份同一条纪律)。
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".sheet-*.xlsx")
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if err := ooxmlpkg.WriteXLSX(tmp, toOOXMLBook(book)); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return fmt.Errorf("落盘失败: %w", err)
	}
	return nil
}

// sheetTable 预览里的「表名 + 表格块」。
type sheetTable struct {
	name string
	rows [][]sdk.DocCell
}

// sheetTables 从预览结果里按顺序取 (sheet 块, 紧跟的 table 块)。
func sheetTables(v *sdk.DocView) []sheetTable {
	var out []sheetTable
	cur := ""
	hasName := false
	for _, b := range v.Blocks {
		switch b.Kind {
		case sdk.DocBlockSheet:
			cur = b.Text
			hasName = true
		case sdk.DocBlockTable:
			name := cur
			if !hasName {
				name = ""
			}
			out = append(out, sheetTable{name: name, rows: b.Rows})
			hasName = false
			cur = ""
		}
	}
	return out
}

// toOOXMLBook sdk.SheetBook → internal/ooxml.Workbook(两个形状同构,只换包)。
func toOOXMLBook(b sdk.SheetBook) ooxmlpkg.Workbook {
	wb := ooxmlpkg.Workbook{Sheets: make([]ooxmlpkg.Sheet, 0, len(b.Sheets))}
	for _, sh := range b.Sheets {
		rows := make([][]ooxmlpkg.Cell, 0, len(sh.Rows))
		for _, r := range sh.Rows {
			line := make([]ooxmlpkg.Cell, 0, len(r))
			for _, c := range r {
				line = append(line, ooxmlpkg.Cell{
					Text: c.Text, Number: c.Number, Formula: c.Formula, CachedValue: c.Cached,
					Format: c.Format, ColSpan: c.ColSpan, RowSpan: c.RowSpan,
				})
			}
			rows = append(rows, line)
		}
		wb.Sheets = append(wb.Sheets, ooxmlpkg.Sheet{
			Name: sh.Name, Rows: rows, ColWidths: sh.ColWidths, RowHeights: sh.RowHeights,
			FreezeRow: sh.FreezeRow, FreezeCol: sh.FreezeCol, AutoFilter: sh.AutoFilter,
		})
	}
	return wb
}
