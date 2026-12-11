// sheets.go:表格三工具(P3-3d)—— sheet_read_range / sheet_write / sheet_formula。
//
// 为什么归 tool-doc 而不是 host-docview:它们是**模型侧工具**(L2 通用),与
// read_document/doc_open/doc_list 同属"文档域能力";实现走 sdk 的 ctx.sheets 契约,
// 所以 tool-doc 不需要 import 任何 internal/*(红线)。
//
// 三条口径(都写在工具描述里,让模型一眼能判断能不能用):
//   - 读=**文本口径**:数字按十进制保真、日期/百分比按单元格格式渲染 —— 与预览里看到的一致;
//   - 写=**只写新文件**(或显式 overwrite):不提供"改写已有工作簿"。我们的写出子集不覆盖图表/
//     条件格式/数据验证,覆盖真实报表就等于"看起来写成功、打开少半张表";
//   - **不支持项明说**:图表/图片/合并以外的样式/公式求值/跨表引用 —— 说了不支持,而不是近似。
package tooldoc

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// sheetTools 表格工具实现(共享 ctx.sheets 服务)。
type sheetTools struct {
	sheets sdk.SheetsService
}

// registerSheetTools 注册三个表格工具。
func (t *sheetTools) register(r sdk.ToolRegistry) sdk.Disposer {
	d1 := r.Register(&sheetTool{name: "sheet_read_range", t: t})
	d2 := r.Register(&sheetTool{name: "sheet_write", t: t})
	d3 := r.Register(&sheetTool{name: "sheet_formula", t: t})
	return func() { d1(); d2(); d3() }
}

// sheetTool 单个具名表格工具。
type sheetTool struct {
	name string
	t    *sheetTools
}

func (x *sheetTool) Definition() sdk.ToolDefinition {
	switch x.name {
	case "sheet_read_range":
		return sdk.ToolDefinition{
			Name:       "sheet_read_range",
			PathParams: []sdk.PathParam{{Arg: "file_path", Access: sdk.PathRead}},
			Description: "按范围读 xlsx 工作表的单元格(0-based 行列;不写 rows/cols = 到底,仍受预算约束)。" +
				"值是**文本口径**:数字按十进制保真(19 位订单号不会被抹零)、日期/百分比按单元格格式渲染。" +
				"返回 JSON:{sheet,row,col,cells[][],totalRows,totalCols,truncated,warnings[]}。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []any{"file_path"},
				"properties": map[string]any{
					"file_path": map[string]any{"type": "string", "description": "xlsx 路径(相对工作区或绝对)"},
					"sheet":     map[string]any{"type": "string", "description": "工作表名(缺省 = 第一张)"},
					"row":       map[string]any{"type": "integer", "description": "起始行(0-based,默认 0)"},
					"col":       map[string]any{"type": "integer", "description": "起始列(0-based,默认 0)"},
					"rows":      map[string]any{"type": "integer", "description": "取多少行(0 = 到底)"},
					"cols":      map[string]any{"type": "integer", "description": "取多少列(0 = 到底)"},
				},
			},
		}
	case "sheet_write":
		return sdk.ToolDefinition{
			Name:       "sheet_write",
			PathParams: []sdk.PathParam{{Arg: "file_path", Access: sdk.PathWrite}},
			Description: "把一张或多张表写成 **新的 xlsx 文件**(已存在需 overwrite=true,否则显式拒绝)。" +
				"单元格可选文本/数值(十进制字符串原文)/公式/数字格式/合并跨度;支持列宽行高、冻结、自动筛选。" +
				"**不支持**:图表、图片、条件格式、数据验证、字体边框填充 —— 需要这些请让用户用 Excel 做。" +
				"数值一律按字符串原样写入(不经浮点),所以 19 位数字与长小数不会掉精度。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []any{"file_path", "sheets"},
				"properties": map[string]any{
					"file_path": map[string]any{"type": "string", "description": "目标 .xlsx 路径"},
					"overwrite": map[string]any{"type": "boolean", "description": "目标已存在时是否覆盖(默认 false)"},
					"sheets": map[string]any{
						"type":        "array",
						"description": "工作表数组:[{name, rows:[[{text|number|formula,cached,format,colspan,rowspan}]], col_widths?, row_heights?, freeze_row?, freeze_col?, auto_filter?}]",
						"items":       map[string]any{"type": "object"},
					},
				},
			},
		}
	case "sheet_formula":
		return sdk.ToolDefinition{
			Name:       "sheet_formula",
			PathParams: []sdk.PathParam{{Arg: "file_path", Access: sdk.PathWrite}},
			Description: "写一个带公式的单元格到 **新文件**(与 sheet_write 同一写出子集:整份工作簿由 rows 给出)。" +
				"公式不含前导 '=';**不重算** —— cached 给了就写缓存值,没给就不写 <v>(由 Excel 打开时算)," +
				"读回时没有缓存值的格子会被标告警。想要'算好的数'请让模型/配方自己算,别指望我们求值。",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []any{"file_path", "sheet", "cell", "formula"},
				"properties": map[string]any{
					"file_path": map[string]any{"type": "string", "description": "目标 .xlsx 路径"},
					"sheet":     map[string]any{"type": "string", "description": "工作表名"},
					"cell":      map[string]any{"type": "string", "description": "单元格引用(如 B2)"},
					"formula":   map[string]any{"type": "string", "description": "公式正文(不含 '=',如 SUM(B2:B9))"},
					"cached":    map[string]any{"type": "string", "description": "缓存值(十进制字符串;省略 = 不写 <v>)"},
					"rows":      map[string]any{"type": "array", "description": "整张表的其它单元格(同 sheet_write 的 rows 形状)"},
					"overwrite": map[string]any{"type": "boolean", "description": "目标已存在时是否覆盖(默认 false)"},
				},
			},
		}
	}
	return sdk.ToolDefinition{Name: x.name}
}

func (x *sheetTool) Execute(ctx context.Context, raw string) (any, error) {
	switch x.name {
	case "sheet_read_range":
		return x.t.readRange(ctx, raw)
	case "sheet_write":
		return x.t.write(ctx, raw)
	case "sheet_formula":
		return x.t.formula(ctx, raw)
	}
	return nil, fmt.Errorf("未知工具 %q", x.name)
}

// readRange sheet_read_range。
func (t *sheetTools) readRange(ctx context.Context, raw string) (any, error) {
	var a struct {
		FilePath string `json:"file_path"`
		Sheet    string `json:"sheet"`
		Row      int    `json:"row"`
		Col      int    `json:"col"`
		Rows     int    `json:"rows"`
		Cols     int    `json:"cols"`
	}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return nil, fmt.Errorf("sheet_read_range 参数解析失败: %w", err)
	}
	if strings.TrimSpace(a.FilePath) == "" {
		return nil, fmt.Errorf("sheet_read_range: 缺少 file_path")
	}
	return t.sheets.ReadRange(ctx, sdk.SheetRangeRequest{
		Path: a.FilePath, Sheet: a.Sheet, Row: a.Row, Col: a.Col, Rows: a.Rows, Cols: a.Cols,
	})
}

// write sheet_write。
func (t *sheetTools) write(ctx context.Context, raw string) (any, error) {
	var a writeArgs
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return nil, fmt.Errorf("sheet_write 参数解析失败: %w", err)
	}
	if strings.TrimSpace(a.FilePath) == "" {
		return nil, fmt.Errorf("sheet_write: 缺少 file_path")
	}
	book, err := a.book()
	if err != nil {
		return nil, err
	}
	if err := t.sheets.Write(ctx, a.FilePath, book, a.Overwrite); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "path": a.FilePath, "sheets": len(book.Sheets)}, nil
}

// formula sheet_formula:整份工作簿由 rows 给出,再把 formula 写进指定单元格。
func (t *sheetTools) formula(ctx context.Context, raw string) (any, error) {
	var a struct {
		FilePath  string       `json:"file_path"`
		Sheet     string       `json:"sheet"`
		Cell      string       `json:"cell"`
		Formula   string       `json:"formula"`
		Cached    string       `json:"cached"`
		Rows      [][]cellJSON `json:"rows"`
		Overwrite bool         `json:"overwrite"`
	}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return nil, fmt.Errorf("sheet_formula 参数解析失败: %w", err)
	}
	if strings.TrimSpace(a.FilePath) == "" || strings.TrimSpace(a.Sheet) == "" {
		return nil, fmt.Errorf("sheet_formula: 需要 file_path 与 sheet")
	}
	if strings.TrimSpace(a.Formula) == "" {
		return nil, fmt.Errorf("sheet_formula: 需要 formula")
	}
	if strings.TrimSpace(a.Cell) == "" {
		return nil, fmt.Errorf("sheet_formula: 需要 cell(如 B2)")
	}
	row, col, err := parseCellRef(a.Cell)
	if err != nil {
		return nil, err
	}
	rows := make([][]sdk.SheetCell, 0, len(a.Rows))
	for _, r := range a.Rows {
		line := make([]sdk.SheetCell, 0, len(r))
		for _, c := range r {
			line = append(line, c.toCell())
		}
		rows = append(rows, line)
	}
	for len(rows) <= row {
		rows = append(rows, nil)
	}
	for len(rows[row]) <= col {
		rows[row] = append(rows[row], sdk.SheetCell{})
	}
	rows[row][col] = sdk.SheetCell{Formula: strings.TrimPrefix(a.Formula, "="), Cached: a.Cached}
	book := sdk.SheetBook{Sheets: []sdk.SheetData{{Name: a.Sheet, Rows: rows}}}
	if err := t.sheets.Write(ctx, a.FilePath, book, a.Overwrite); err != nil {
		return nil, err
	}
	out := map[string]any{"ok": true, "path": a.FilePath, "cell": a.Cell, "formula": a.Formula}
	if a.Cached == "" {
		out["note"] = "没有缓存值:文件里的该格不带 <v>,Excel 打开时会重算;我们自己的读取会标告警"
	}
	return out, nil
}

// sheetPayload sheet_write 的入参形状。
type sheetPayload struct {
	Name       string             `json:"name"`
	Rows       [][]cellJSON       `json:"rows"`
	ColWidths  map[string]float64 `json:"col_widths"`
	RowHeights map[string]float64 `json:"row_heights"`
	FreezeRow  int                `json:"freeze_row"`
	FreezeCol  int                `json:"freeze_col"`
	AutoFilter bool               `json:"auto_filter"`
}

// cellJSON 一个单元格的入参形状(字段名面向模型,比 Go 名短)。
type cellJSON struct {
	Text    string `json:"text"`
	Number  string `json:"number"`
	Formula string `json:"formula"`
	Cached  string `json:"cached"`
	Format  string `json:"format"`
	ColSpan int    `json:"colspan"`
	RowSpan int    `json:"rowspan"`
}

func (c cellJSON) toCell() sdk.SheetCell {
	return sdk.SheetCell{
		Text: c.Text, Number: c.Number, Formula: strings.TrimPrefix(c.Formula, "="),
		Cached: c.Cached, Format: c.Format, ColSpan: c.ColSpan, RowSpan: c.RowSpan,
	}
}

// writeArgs sheet_write 的入参。
type writeArgs struct {
	FilePath  string         `json:"file_path"`
	Overwrite bool           `json:"overwrite"`
	Sheets    []sheetPayload `json:"sheets"`
}

// book 入参 → 域模型(数字键的 JSON 对象要转成 1-based 的 int 键)。
func (a writeArgs) book() (sdk.SheetBook, error) {
	if len(a.Sheets) == 0 {
		return sdk.SheetBook{}, fmt.Errorf("sheet_write: sheets 为空(至少一张表)")
	}
	book := sdk.SheetBook{Sheets: make([]sdk.SheetData, 0, len(a.Sheets))}
	for _, sh := range a.Sheets {
		if strings.TrimSpace(sh.Name) == "" {
			return sdk.SheetBook{}, fmt.Errorf("sheet_write: 每张表都要 name")
		}
		rows := make([][]sdk.SheetCell, 0, len(sh.Rows))
		for _, r := range sh.Rows {
			line := make([]sdk.SheetCell, 0, len(r))
			for _, c := range r {
				line = append(line, c.toCell())
			}
			rows = append(rows, line)
		}
		book.Sheets = append(book.Sheets, sdk.SheetData{
			Name: sh.Name, Rows: rows,
			ColWidths:  numKeyMap(sh.ColWidths),
			RowHeights: numKeyMap(sh.RowHeights),
			FreezeRow:  sh.FreezeRow, FreezeCol: sh.FreezeCol, AutoFilter: sh.AutoFilter,
		})
	}
	return book, nil
}

// numKeyMap "1" → 1(JSON 对象的键只能是字符串;域模型是 1-based 列号)。
func numKeyMap(m map[string]float64) map[int]float64 {
	if len(m) == 0 {
		return nil
	}
	out := make(map[int]float64, len(m))
	for k, v := range m {
		var n int
		if _, err := fmt.Sscanf(k, "%d", &n); err == nil && n > 0 {
			out[n] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// parseCellRef "B2" → (行 1, 列 1)(0-based)。
func parseCellRef(ref string) (int, int, error) {
	s := strings.ToUpper(strings.TrimSpace(ref))
	if s == "" {
		return 0, 0, fmt.Errorf("单元格引用为空")
	}
	col, i := 0, 0
	for ; i < len(s); i++ {
		c := s[i]
		if c < 'A' || c > 'Z' {
			break
		}
		col = col*26 + int(c-'A'+1)
	}
	if i == 0 || i == len(s) {
		return 0, 0, fmt.Errorf("单元格引用不合法:%q(应形如 B2)", ref)
	}
	row := 0
	for ; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, 0, fmt.Errorf("单元格引用不合法:%q(应形如 B2)", ref)
		}
		row = row*10 + int(c-'0')
	}
	if row < 1 || col < 1 {
		return 0, 0, fmt.Errorf("单元格引用不合法:%q(行列都从 1 开始)", ref)
	}
	return row - 1, col - 1, nil
}
