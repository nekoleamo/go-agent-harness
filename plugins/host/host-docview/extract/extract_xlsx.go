// xlsx 抽取器(D3):自研 OOXML 抽取(xl/workbook.xml + worksheets/sheetN.xml 流式解析)。
//
// 覆盖(对齐 DOC_PREVIEW_PLAN §5.3):
//   - 工作表清单(名/顺序/隐藏)、按请求 sheet 取单表(sheet 块 + 网格)
//   - 共享串**惰性建索引**(先扫工作表收集被引用下标,再按需物化 → 百万串不全量常驻)
//   - 单元格类型 s(共享)/inlineStr/str(公式串结果)/b/n;`<f>` 只取缓存值 `<v>`(不重算)
//   - 数字格式:styles.xml cellXfs → numFmtId;内建日期表 + 自定义格式判定 → ISO 日期;百分比
//   - 合并单元格(mergeCells)→ ColSpan/RowSpan,covered 单元格跳过
//   - 行/列/单元格三重封顶 + 稀疏空行折叠(连续空行 → note)+ Truncated/Warnings
package extract

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// xlsxEmptyRowFold 连续空行折叠阈值(超过则折叠为一条 note)。
const xlsxEmptyRowFold = 3

// xlsxSheet 工作表元信息。
type xlsxSheet struct {
	Name  string
	RelID string
	State string
}

// xlsxStyleCell 一个 cellXf(仅取数字格式)。
type xlsxStyleCell struct {
	NumFmtID int `xml:"numFmtId,attr"`
}

// xlsxStyles 数字格式表。
type xlsxStyles struct {
	xfs       []xlsxStyleCell
	custom    map[int]string // numFmtId → formatCode
	dateXf    map[int]bool   // xf 下标 → 日期格式
	percentXf map[int]bool   // xf 下标 → 百分比格式
}

// builtinDateFmts Excel 内建日期/时间格式 id。
var builtinDateFmts = map[int]bool{
	14: true, 15: true, 16: true, 17: true, 18: true, 19: true, 20: true, 21: true, 22: true,
	27: true, 28: true, 29: true, 30: true, 31: true, 32: true, 33: true, 34: true, 35: true, 36: true,
	45: true, 46: true, 47: true,
	50: true, 51: true, 52: true, 53: true, 54: true, 55: true, 56: true, 57: true, 58: true,
}

// builtinPercentFmts Excel 内建百分比格式 id(9/10)。
var builtinPercentFmts = map[int]bool{9: true, 10: true}

// extractXLSX xlsx → 块模型(sheet 块 + table 块)。
func XLSX(ctx context.Context, s Host, abs string, fi os.FileInfo, req sdk.DocRequest, format sdk.DocFormat) (*sdk.DocView, error) {
	o, err := openOOXML(abs, s.Budget())
	if err != nil {
		return nil, err
	}
	defer o.Close()

	v := BaseView(req, abs, fi.Size(), fi.ModTime().UnixNano(), format)
	sheets, err := xlsxSheetList(o)
	if err != nil {
		return nil, err
	}
	if len(sheets) == 0 {
		v.Blocks = []sdk.DocBlock{{Kind: sdk.DocBlockNote, Text: "xlsx 无工作表"}}
		return v, nil
	}
	styles := xlsxLoadStyles(o)
	v.Sheets = make([]sdk.DocSheet, 0, len(sheets))

	idx := req.Sheet
	if idx < 0 || idx >= len(sheets) {
		idx = 0
	}
	// 先建工作表元信息(需要每表行列数 → 轻量扫描标题行/维度;顺带统计隐藏行/列)
	hiddenRows, hiddenCols := 0, 0
	for _, sh := range sheets {
		part := xlsxSheetPart(o, sh)
		rows, cols, hr, hc := xlsxSheetSize(o, part)
		v.Sheets = append(v.Sheets, sdk.DocSheet{
			Name: sh.Name, Rows: rows, Cols: cols,
			Hidden: strings.EqualFold(sh.State, "hidden") || strings.EqualFold(sh.State, "veryHidden"),
		})
		if sh.Name == sheets[idx].Name {
			hiddenRows, hiddenCols = hr, hc
		}
	}
	// 当前表:块模型
	part := xlsxSheetPart(o, sheets[idx])
	blocks, trunc, warns, err := xlsxParseSheet(ctx, s, o, part, sheets[idx].Name, styles)
	if err != nil {
		return nil, err
	}
	// DOC-2:xlsx 批注(legacy + 回复式)/文本框/内嵌图片/隐藏行列(此前静默丢失)。
	// 必须在 o.warnings 汇总**之前**调用:内部经 o.addWarning 记的告警需一并收进 v.Warnings。
	extra, xwarns := xlsxSheetAnnotations(s, o, part, sheets[idx].Name, hiddenRows, hiddenCols)
	v.Blocks = append(blocks, extra...)
	v.Truncated = append(v.Truncated, trunc...)
	v.Warnings = append(v.Warnings, warns...)
	v.Warnings = append(v.Warnings, o.Warnings...)
	v.Warnings = append(v.Warnings, xwarns...)
	if len(v.Sheets) > 1 {
		v.Warnings = append(v.Warnings, fmt.Sprintf("工作簿共 %d 个工作表,当前显示第 %d 个(%s);其余表用 Web 面板/--sheet 切换", len(v.Sheets), idx+1, sheets[idx].Name))
	}
	return v, nil
}

// xlsxSheetList 解析 workbook.xml 的工作表顺序/名称/隐藏状态。
func xlsxSheetList(o *ooxml) ([]xlsxSheet, error) {
	main := o.mainPart("xlsx")
	if main == "" || !o.has(main) {
		return nil, fmt.Errorf("%w: xlsx 缺少主工作簿部件", sdk.ErrDocParse)
	}
	rc, err := o.reader(main)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	var wb struct {
		Sheets []struct {
			Name    string `xml:"name,attr"`
			SheetID string `xml:"sheetId,attr"`
			State   string `xml:"state,attr"`
			RID     string `xml:"id,attr"`
		} `xml:"sheets>sheet"`
	}
	if err := xml.NewDecoder(rc).Decode(&wb); err != nil {
		return nil, fmt.Errorf("%w: workbook.xml 解析失败: %v", sdk.ErrDocParse, err)
	}
	out := make([]xlsxSheet, 0, len(wb.Sheets))
	for _, sh := range wb.Sheets {
		out = append(out, xlsxSheet{Name: sh.Name, RelID: sh.RID, State: sh.State})
	}
	return out, nil
}

// xlsxSheetPart 工作表部件路径(经 workbook rels 解析;失败回退 worksheets/sheetN.xml)。
func xlsxSheetPart(o *ooxml, sh xlsxSheet) string {
	if rel, ok := o.rels(o.mainPart("xlsx"))[sh.RelID]; ok {
		return rel.Target
	}
	return "xl/worksheets/sheet1.xml"
}

// xlsxSheetSize 轻量扫描工作表取维度(仅读 sheetData 的行/列上界)+ 隐藏行/列统计(DOC-2)。
func xlsxSheetSize(o *ooxml, part string) (rows, cols, hiddenRows, hiddenCols int) {
	rc, err := o.reader(part)
	if err != nil {
		return 0, 0, 0, 0
	}
	defer rc.Close()
	dec := xml.NewDecoder(rc)
	dec.Strict = false
	inRow := false
	rowCells := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "row":
				if inRow {
					if rowCells > cols {
						cols = rowCells
					}
					rowCells = 0
				}
				inRow = true
				rows++
				if xmlBoolAttr(t, "hidden") {
					hiddenRows++
				}
			case "col":
				if xmlBoolAttr(t, "hidden") {
					hiddenCols++
				}
			case "c":
				if inRow {
					rowCells++
				}
			}
		case xml.EndElement:
			if t.Name.Local == "row" && inRow {
				if rowCells > cols {
					cols = rowCells
				}
				rowCells = 0
				inRow = false
			}
		}
	}
	return rows, cols, hiddenRows, hiddenCols
}

// xlsxParseSheet 解析单个工作表 → 块(sheet 块 + 单个 table 块;空行折叠为一行提示)。
// 行号映射(rowMap:原始 0-based 行 → 表内行下标)保证合并区域在折叠后仍指向正确行。
func xlsxParseSheet(ctx context.Context, s Host, o *ooxml, part, name string, styles *xlsxStyles) ([]sdk.DocBlock, []string, []string, error) {
	var trunc, warns []string

	used, err := xlsxUsedSharedStrings(ctx, o, part, s.Budget())
	if err != nil {
		return nil, nil, nil, err
	}
	shared, err := xlsxLoadSharedStrings(ctx, o, used, s.Budget())
	if err != nil {
		return nil, nil, nil, err
	}
	merges, err := xlsxMergeCells(o, part)
	if err != nil {
		warns = append(warns, "xlsx 合并单元格信息解析失败:"+err.Error())
	}

	var rows [][]sdk.DocCell
	rowMap := map[int]int{}
	emptyRun := 0
	rowIdx := -1
	maxCols := 0
	capped := false

	rc, err := o.reader(part)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rc.Close()
	dec := xml.NewDecoder(rc)
	dec.Strict = false

	var inRow bool
	var curRow int
	var cells []sdk.DocCell
	var cellRef, cellType string
	cellStyle := -1
	var inV, inT bool
	var valStr, inlineStr strings.Builder
	seenSheetData := false
	hasFormula := false
	formulaMiss := 0

	for {
		if err := ctx.Err(); err != nil {
			warns = append(warns, "解析超时,结果为部分内容")
			break
		}
		if capped {
			break
		}
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			warns = append(warns, fmt.Sprintf("工作表解析中断: %v", err))
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "sheetData":
				seenSheetData = true
			case "row":
				if !seenSheetData {
					continue
				}
				inRow = true
				curRow = xlsxRowIndex(t, rowIdx+1)
				cells = nil
				if curRow > rowIdx+1 { // 稀疏:缺行按空行累积
					emptyRun += curRow - rowIdx - 1
				}
			case "c":
				if !inRow {
					continue
				}
				cellRef = xmlAttr(t, "r")
				cellType = xmlAttr(t, "t")
				hasFormula = false
				cellStyle = -1
				if sv := xmlAttr(t, "s"); sv != "" {
					if n, err := strconv.Atoi(sv); err == nil {
						cellStyle = n
					}
				}
			case "f":
				// 公式元素(P3-3a):只记"这里有个公式"。**不重算** —— 求值是 Excel 的事,
				// 这里只负责把"值可能缺失"这件事如实告诉调用方(见 </c> 的分支)。
				hasFormula = true
			case "v":
				inV = true
			case "t":
				if !inV {
					inT = true
				}
			case "is":
				inlineStr.Reset()
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v":
				inV = false
			case "t":
				inT = false
			case "c":
				if !inRow {
					continue
				}
				col := xlsxColIndex(cellRef, len(cells))
				text := xlsxCellText(cellType, valStr.String(), inlineStr.String(), cellStyle, shared, styles)
				if hasFormula && strings.TrimSpace(valStr.String()) == "" && strings.TrimSpace(inlineStr.String()) == "" {
					// 有公式、没有缓存值:沉默给空串会让对账"少一行却不报错"。
					// 显式告警 + 单元格里留可见占位(模型/用户都能看出这里缺一次计算)。
					text = "(公式无缓存值)"
					formulaMiss++
					if formulaMiss <= maxFormulaWarns {
						warns = append(warns, fmt.Sprintf(
							"单元格 %s 有公式但没有缓存值(未在 Excel 里保存过计算结果;gah 不重算公式),该格显示为 %q",
							cellRef, text))
					}
				}
				hasFormula = false
				for len(cells) < col {
					cells = append(cells, sdk.DocCell{})
				}
				cells = append(cells, sdk.DocCell{Text: truncCell(text, s.Budget().MaxCellChars), Numeric: cellType == "" || cellType == "n"})
				valStr.Reset()
				inlineStr.Reset()
			case "row":
				if !inRow {
					continue
				}
				inRow = false
				rowIdx = curRow
				isEmpty := true
				for _, c := range cells {
					if strings.TrimSpace(c.Text) != "" {
						isEmpty = false
						break
					}
				}
				if isEmpty {
					emptyRun++
					continue
				}
				// 非空行:先把积压的空行折叠成一行提示(保持单表网格)
				if emptyRun > xlsxEmptyRowFold {
					rowMap[rowIdx-emptyRun] = len(rows)
					rows = append(rows, []sdk.DocCell{{Text: fmt.Sprintf("⋯ 省略 %d 个空行", emptyRun)}})
				} else if emptyRun > 0 {
					for i := 0; i < emptyRun; i++ {
						rowMap[rowIdx-emptyRun+i] = len(rows)
						rows = append(rows, []sdk.DocCell{})
					}
				}
				emptyRun = 0
				if len(cells) > maxCols {
					maxCols = len(cells)
				}
				if len(rows) >= s.Budget().MaxTableRows {
					capped = true
					trunc = append(trunc, fmt.Sprintf("rows:%d+/%d", len(rows), rowIdx+1))
					warns = append(warns, fmt.Sprintf("工作表行数超出预算 %d,已截断", s.Budget().MaxTableRows))
					break
				}
				rowMap[rowIdx] = len(rows)
				rows = append(rows, cells)
			}
		case xml.CharData:
			if inV {
				valStr.WriteString(string(t))
			} else if inT {
				inlineStr.WriteString(string(t))
			}
		}
	}
	if emptyRun > xlsxEmptyRowFold && !capped {
		rowMap[rowIdx-emptyRun+1] = len(rows)
		rows = append(rows, []sdk.DocCell{{Text: fmt.Sprintf("⋯ 省略 %d 个空行", emptyRun)}})
	}
	if formulaMiss > maxFormulaWarns {
		warns = append(warns, fmt.Sprintf("另有 %d 个单元格有公式但无缓存值(只列了前 %d 条)",
			formulaMiss-maxFormulaWarns, maxFormulaWarns))
	}
	if maxCols > s.Budget().MaxTableCols {
		trunc = append(trunc, fmt.Sprintf("cols:%d/%d", s.Budget().MaxTableCols, maxCols))
		warns = append(warns, fmt.Sprintf("工作表列数 %d 超出预算 %d,已截断", maxCols, s.Budget().MaxTableCols))
		for i := range rows {
			if len(rows[i]) > s.Budget().MaxTableCols {
				rows[i] = rows[i][:s.Budget().MaxTableCols]
			}
		}
	}

	var blocks []sdk.DocBlock
	if name != "" {
		blocks = append(blocks, sdk.DocBlock{Kind: sdk.DocBlockSheet, Text: name})
	}
	blk := sdk.DocBlock{Kind: sdk.DocBlockTable, Rows: rows}
	if len(merges) > 0 {
		blk = applyMergesToTable(blk, merges, rowMap)
	}
	blocks = append(blocks, blk)
	if len(rows) == 0 {
		blocks = append(blocks, sdk.DocBlock{Kind: sdk.DocBlockNote, Text: "工作表为空"})
	}
	return blocks, trunc, warns, nil
}

// maxFormulaWarns 公式缺缓存值的告警条数上限(多表大文件下否则会刷屏;
// 超出的部分在段末汇总一条 —— 既不静默,也不淹没有用信息)。
const maxFormulaWarns = 8

// xlsxMerge 一条合并区域(A1:B2,均 0-based 闭区间)。
type xlsxMerge struct {
	r1, c1, r2, c2 int
}

// xlsxCellText 单元格取值(共享串/内联串/布尔/公式串结果/数值+日期格式)。
func xlsxCellText(cellType, v, inline string, xf int, shared []string, styles *xlsxStyles) string {
	switch cellType {
	case "s":
		if idx, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && idx >= 0 && idx < len(shared) {
			return shared[idx]
		}
		return ""
	case "inlineStr":
		return inline
	case "b":
		if strings.TrimSpace(v) == "1" {
			return "TRUE"
		}
		return "FALSE"
	case "str":
		return v
	default:
		return xlsxFormatNumber(v, xf, styles)
	}
}

// xmlAttr 取元素属性(命名空间无关)。
func xmlAttr(t xml.StartElement, local string) string {
	for _, a := range t.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// xlsxUsedSharedStrings 第一遍扫描:收集被引用的共享串下标(预算内的单元格)。
func xlsxUsedSharedStrings(ctx context.Context, o *ooxml, part string, b Budget) (map[int]bool, error) {
	used := map[int]bool{}
	rc, err := o.reader(part)
	if err != nil {
		return used, err
	}
	defer rc.Close()
	dec := xml.NewDecoder(rc)
	dec.Strict = false
	count := 0
	limit := b.MaxTableRows * maxInt(b.MaxTableCols, 1) * 4
	var cellType string
	var inV bool
	var buf strings.Builder
	for {
		if err := ctx.Err(); err != nil {
			return used, nil
		}
		tok, err := dec.Token()
		if err == io.EOF || err != nil {
			return used, nil
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "c":
				cellType = xmlAttr(t, "t")
				buf.Reset()
			case "v":
				inV = true
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "v":
				inV = false
			case "c":
				if cellType == "s" && count < limit {
					if idx, err := strconv.Atoi(strings.TrimSpace(buf.String())); err == nil {
						used[idx] = true
						count++
					}
				}
			}
		case xml.CharData:
			if inV {
				buf.WriteString(string(t))
			}
		}
	}
}

// xlsxLoadSharedStrings 第二遍:只物化被引用的共享串(百万串不全量常驻)。
func xlsxLoadSharedStrings(ctx context.Context, o *ooxml, used map[int]bool, b Budget) ([]string, error) {
	out := map[int]string{}
	if len(used) == 0 || !o.has("xl/sharedStrings.xml") {
		return nil, nil
	}
	rc, err := o.reader("xl/sharedStrings.xml")
	if err != nil {
		return nil, nil
	}
	defer rc.Close()
	dec := xml.NewDecoder(rc)
	dec.Strict = false
	idx := -1
	inSi, inT := false, false
	var sb strings.Builder
	for {
		if err := ctx.Err(); err != nil {
			break
		}
		tok, err := dec.Token()
		if err == io.EOF || err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "si":
				idx++
				inSi = true
				sb.Reset()
			case "t":
				if inSi {
					inT = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "si":
				inSi = false
				if used[idx] {
					out[idx] = sb.String()
				}
			}
		case xml.CharData:
			if inT {
				sb.WriteString(string(t))
			}
		}
	}
	// 转成下标索引切片(仅到最大被引用下标)
	maxIdx := -1
	for i := range used {
		if i > maxIdx {
			maxIdx = i
		}
	}
	arr := make([]string, maxIdx+1)
	for i, v := range out {
		if i < len(arr) {
			arr[i] = v
		}
	}
	return arr, nil
}
