// extract_docx_table.go:docx 表格状态机与文本/属性小工具(P3-3b 从 extract_docx.go 拆出)。
//
// 为什么拆:表格那一段是**独立的状态迁移**(startTable/endCell/endRow/endTable),与正文
// 段落/run 的遍历没有共享变量;xml 属性取值与 run 规范化也属于"到处都要用的小工具"。
package extract

import (
	"encoding/xml"
	"fmt"
	"strings"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// startTable 表格开始。
func (p *docxParser) startTable() {
	p.inTable = true
	p.rows = nil
	p.head = nil
	p.row = nil
	p.firstBold = false
	p.mergeCol = map[int]int{}
	p.mergeSpan = map[[2]int]int{}
	p.mergeAt = map[[2]int]int{}
	p.pendingMerge = -1
	p.pendImgs = nil
}

// endCell 单元格落定。
func (p *docxParser) endCell() {
	if p.cell == nil {
		return // vMerge continue:已合入上方
	}
	cell := p.cell
	runs, text := normalizeRuns(p.cellRuns)
	cell.Text = text
	cell.Numeric = isNumeric(text)
	p.row = append(p.row, *cell)
	if p.pendingMerge >= 0 {
		p.mergeAt[[2]int{len(p.rows), p.pendingMerge}] = len(p.row) - 1
		p.pendingMerge = -1
	}
	p.rowBold = append(p.rowBold, runsAllBold(runs))
	p.cell = nil
	p.cellRuns = nil
	p.colIdx++
	p.para = nil
	if len(p.pendImgs) > 0 {
		p.o.addWarning("docx 表格内图片暂不导出(仅保留文字)")
		p.pendImgs = nil
	}
}

// endRow 行落定(显式 tblHeader → 表头;否则首行整行加粗 → 表头启发)。
func (p *docxParser) endRow() {
	if len(p.row) == 0 {
		return
	}
	isFirst := len(p.rows) == 0 && p.head == nil
	switch {
	case p.headFlag && p.head == nil:
		p.head = append([]sdk.DocCell(nil), p.row...)
	case isFirst:
		allBold := len(p.rowBold) > 0
		for _, b := range p.rowBold {
			allBold = allBold && b
		}
		p.firstBold = allBold
		p.rows = append(p.rows, p.row)
	default:
		p.rows = append(p.rows, p.row)
	}
	p.row = nil
	p.rowBold = nil
}

// endTable 表格落定(行列/单元格三重封顶)。
func (p *docxParser) endTable() {
	p.inTable = false
	// vMerge 回填必须先于表头提升/行截断:锚行下标是相对 p.rows 记录的
	for key, extra := range p.mergeSpan {
		ai, ok := p.mergeAt[key]
		if !ok || key[0] >= len(p.rows) || ai >= len(p.rows[key[0]]) {
			continue
		}
		p.rows[key[0]][ai].RowSpan = 1 + extra
	}
	p.mergeSpan = map[[2]int]int{}
	p.mergeAt = map[[2]int]int{}
	p.mergeCol = map[int]int{}

	rows := p.rows
	head := p.head
	if head == nil && p.firstBold && len(rows) > 0 {
		head = rows[0]
		rows = rows[1:]
	}
	p.rows, p.head, p.firstBold = nil, nil, false
	if head == nil && len(rows) == 0 {
		return
	}
	blk := sdk.DocBlock{Kind: sdk.DocBlockTable}
	// 表头单元格按 ColSpan 展开(Head 为扁平 []string,跨列以空串占位)
	for _, c := range head {
		blk.Head = append(blk.Head, truncCell(c.Text, p.s.Budget().MaxCellChars))
		for i := 1; i < maxInt(c.ColSpan, 1); i++ {
			blk.Head = append(blk.Head, "")
		}
	}
	if len(rows) > p.s.Budget().MaxTableRows {
		p.truncated = append(p.truncated, fmt.Sprintf("rows:%d/%d", p.s.Budget().MaxTableRows, len(rows)))
		p.o.addWarning(fmt.Sprintf("docx 表格行 %d 超出预算 %d,已截断", len(rows), p.s.Budget().MaxTableRows))
		rows = rows[:p.s.Budget().MaxTableRows]
	}
	maxCols := len(blk.Head)
	for _, r := range rows {
		n := 0
		for _, c := range r {
			n += maxInt(c.ColSpan, 1)
		}
		if n > maxCols {
			maxCols = n
		}
	}
	if maxCols > p.s.Budget().MaxTableCols {
		p.truncated = append(p.truncated, fmt.Sprintf("cols:%d/%d", p.s.Budget().MaxTableCols, maxCols))
		p.o.addWarning(fmt.Sprintf("docx 表格列 %d 超出预算 %d,已截断", maxCols, p.s.Budget().MaxTableCols))
		if len(blk.Head) > p.s.Budget().MaxTableCols {
			blk.Head = blk.Head[:p.s.Budget().MaxTableCols]
		}
	}
	for _, r := range rows {
		out := make([]sdk.DocCell, 0, len(r))
		used := 0
		for _, c := range r {
			span := maxInt(c.ColSpan, 1)
			if used+span > p.s.Budget().MaxTableCols {
				break
			}
			used += span
			c.Text = truncCell(c.Text, p.s.Budget().MaxCellChars)
			out = append(out, c)
		}
		blk.Rows = append(blk.Rows, out)
	}
	p.addBlock(blk)
}

// normalizeRuns 合并相邻同格式 run 并生成纯文本。
func normalizeRuns(in []sdk.DocRun) ([]sdk.DocRun, string) {
	if len(in) == 0 {
		return nil, ""
	}
	out := make([]sdk.DocRun, 0, len(in))
	for _, r := range in {
		if len(out) > 0 {
			last := &out[len(out)-1]
			if last.Bold == r.Bold && last.Italic == r.Italic && last.Strike == r.Strike && last.Code == r.Code && last.Link == r.Link {
				last.Text += r.Text
				continue
			}
		}
		out = append(out, r)
	}
	var sb strings.Builder
	for _, r := range out {
		sb.WriteString(r.Text)
	}
	return out, strings.TrimRight(normalizeNewlines(sb.String()), "\n")
}

// runsAllBold 运行序列是否全部加粗(表头启发;无运行视为否)。
func runsAllBold(runs []sdk.DocRun) bool {
	if len(runs) == 0 {
		return false
	}
	for _, r := range runs {
		if strings.TrimSpace(r.Text) == "" {
			continue
		}
		if !r.Bold {
			return false
		}
	}
	return true
}

// attrVal 取属性值(命名空间无关,按 Local 名匹配)。
func attrVal(t xml.StartElement, local string) string {
	for _, a := range t.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// attrInt 取无符号整型属性(无/非法则 nil)。
func attrInt(t xml.StartElement, local string) *int {
	v := attrVal(t, local)
	if v == "" {
		return nil
	}
	n := 0
	for _, r := range v {
		if r < '0' || r > '9' {
			return nil
		}
		n = n*10 + int(r-'0')
	}
	return &n
}

// boolProp OOXML 布尔属性(缺省/1/true = 真;0/false/off = 假)。
func boolProp(t xml.StartElement) bool {
	switch strings.ToLower(attrVal(t, "val")) {
	case "0", "false", "off":
		return false
	}
	return true
}
