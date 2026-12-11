// extract_xlsx_style.go:表格样式、格式判定与坐标换算(P3-3b 从 extract_xlsx.go 拆出)。
//
// 为什么拆:这些函数与"怎么遍历 sheetData"无关 —— 它们是**独立的纯函数**(数字格式判定、
// 行/列引用换算、合并区域应用、数值/日期渲染),既被解析路径用,也要被写侧与 Starlark
// 表格 API 复用。放在一个 800 行的文件尾部,改一处要在一屏里找。
package hostdocview

import (
	"encoding/xml"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// xlsxLoadStyles 解析 styles.xml → 每个 cellXf 的日期/百分比判定。
func xlsxLoadStyles(o *ooxml) *xlsxStyles {
	st := &xlsxStyles{custom: map[int]string{}, dateXf: map[int]bool{}, percentXf: map[int]bool{}}
	if !o.has("xl/styles.xml") {
		return st
	}
	rc, err := o.reader("xl/styles.xml")
	if err != nil {
		return st
	}
	defer rc.Close()
	var doc struct {
		NumFmts []struct {
			NumFmtID   int    `xml:"numFmtId,attr"`
			FormatCode string `xml:"formatCode,attr"`
		} `xml:"numFmts>numFmt"`
		CellXfs []xlsxStyleCell `xml:"cellXfs>xf"`
	}
	if err := xml.NewDecoder(rc).Decode(&doc); err != nil {
		o.addWarning("xlsx styles.xml 解析失败,日期格式回退内建表判定")
		return st
	}
	for _, nf := range doc.NumFmts {
		st.custom[nf.NumFmtID] = nf.FormatCode
	}
	st.xfs = doc.CellXfs
	for i, xf := range doc.CellXfs {
		code := st.custom[xf.NumFmtID]
		if isDateFormat(xf.NumFmtID, code) {
			st.dateXf[i] = true
		}
		if builtinPercentFmts[xf.NumFmtID] || strings.Contains(code, "%") {
			st.percentXf[i] = true
		}
	}
	return st
}

// isDateFormat 判定数字格式是否为日期/时间(内建表 + 自定义格式码扫描)。
func isDateFormat(numFmtID int, code string) bool {
	if builtinDateFmts[numFmtID] {
		return true
	}
	if code == "" {
		return false
	}
	// 去引号字面量与 [..] 段,避免 "yyyy" 之类误判
	var sb strings.Builder
	inQuote := false
	for _, r := range code {
		switch {
		case r == '"':
			inQuote = !inQuote
		case inQuote:
		case r == '[':
			sb.WriteRune(' ')
		case r == ']':
		default:
			sb.WriteRune(r)
		}
	}
	clean := strings.ToLower(sb.String())
	for _, tok := range []string{"yy", "dd", "hh", "ss", "mm"} {
		if strings.Contains(clean, tok) {
			return true
		}
	}
	// 单个 d/m/y 也可能(如 "d/m")——但 "0.00" 这类不含字母则不是
	return strings.ContainsAny(clean, "yd") && !strings.Contains(clean, "general")
}

// xlsxMergeCells 解析 mergeCells 区域(上限 2000 条)。
func xlsxMergeCells(o *ooxml, part string) ([]xlsxMerge, error) {
	rc, err := o.reader(part)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	dec := xml.NewDecoder(rc)
	dec.Strict = false
	var out []xlsxMerge
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, err
		}
		se, ok := tok.(xml.StartElement)
		if !ok || se.Name.Local != "mergeCell" {
			continue
		}
		a, b, ok := strings.Cut(xmlAttr(se, "ref"), ":")
		if !ok {
			continue
		}
		r1, c1 := xlsxRefToCoord(a)
		r2, c2 := xlsxRefToCoord(b)
		if r1 < 0 || r2 < 0 {
			continue
		}
		out = append(out, xlsxMerge{r1: r1, c1: c1, r2: r2, c2: c2})
		if len(out) >= 2000 {
			break
		}
	}
	return out, nil
}

// applyMergesToTable 合并区域 → 表内单元格 ColSpan/RowSpan(经 rowMap 映射;covered 置空)。
func applyMergesToTable(blk sdk.DocBlock, merges []xlsxMerge, rowMap map[int]int) sdk.DocBlock {
	for _, m := range merges {
		top, ok := rowMap[m.r1]
		if !ok || top >= len(blk.Rows) || m.c1 >= len(blk.Rows[top]) {
			continue
		}
		cell := &blk.Rows[top][m.c1]
		if m.c2 > m.c1 {
			cell.ColSpan = m.c2 - m.c1 + 1
		}
		if m.r2 > m.r1 {
			cell.RowSpan = m.r2 - m.r1 + 1
		}
		for r := m.r1; r <= m.r2; r++ {
			tr, ok := rowMap[r]
			if !ok || tr >= len(blk.Rows) {
				continue
			}
			for c := m.c1; c <= m.c2; c++ {
				if tr == top && c == m.c1 {
					continue
				}
				if c < len(blk.Rows[tr]) {
					blk.Rows[tr][c].Text = ""
					blk.Rows[tr][c].Numeric = false
				}
			}
		}
	}
	return blk
}

// xlsxRowIndex 行号(`r` 属性 1-based);缺失则用 fallback(上一行 +1)。
func xlsxRowIndex(t xml.StartElement, fallback int) int {
	if v := xmlAttr(t, "r"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n - 1 // 0-based
		}
	}
	return fallback
}

// xlsxColIndex 单元格列下标(由 ref "B7" 解析;失败用 fallback)。
func xlsxColIndex(ref string, fallback int) int {
	if ref == "" {
		return fallback
	}
	n := 0
	seen := false
	for _, r := range ref {
		switch {
		case r >= 'A' && r <= 'Z':
			n = n*26 + int(r-'A'+1)
			seen = true
		case r >= 'a' && r <= 'z':
			n = n*26 + int(r-'a'+1)
			seen = true
		default:
			if seen {
				return n - 1
			}
			return fallback
		}
	}
	if seen {
		return n - 1
	}
	return fallback
}

// xlsxRefToCoord "A1" → (row0, col0);非法返回 -1。
func xlsxRefToCoord(ref string) (int, int) {
	i := 0
	col := 0
	for i < len(ref) && ((ref[i] >= 'A' && ref[i] <= 'Z') || (ref[i] >= 'a' && ref[i] <= 'z')) {
		c := ref[i]
		if c >= 'a' {
			c -= 32
		}
		col = col*26 + int(c-'A'+1)
		i++
	}
	if i == 0 || i >= len(ref) {
		return -1, -1
	}
	row, err := strconv.Atoi(ref[i:])
	if err != nil || row <= 0 {
		return -1, -1
	}
	return row - 1, col - 1
}

// xlsxFormatNumber 数值/日期格式化(日期按 xf 判定;百分比;其余按**十进制保真**渲染)。
//
// P3-3a:不再经 float64。19 位数字与长小数在 float64 里会掉精度(尾数被抹零 / 只留 6 位小数),
// 而对账场景下"差一分钱"就是错账 —— 数值一律按 raw 十进制字符串精确渲染(见 xlsx_number.go)。
// 日期序列号是唯一的例外:量级小、且按秒取整,用 float64 不会失真。
func xlsxFormatNumber(raw string, xf int, st *xlsxStyles) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	r, ok := decimalRat(raw)
	if !ok {
		return raw // 非数值原样(str/bool 等)
	}
	if st != nil {
		if st.dateXf[xf] {
			return excelSerialToTime(ratToFloat(r)).Format("2006-01-02 15:04:05")
		}
		if st.percentXf[xf] {
			return percentRat(r) + "%"
		}
	}
	return renderDecimal(r)
}

// excelSerialToTime Excel 序列号 → 时间(1900 日期系统,含 1900-02-29 假闰日的偏移修正)。
func excelSerialToTime(serial float64) time.Time {
	days := int(serial)
	frac := serial - float64(days)
	base := time.Date(1899, 12, 31, 0, 0, 0, 0, time.UTC)
	if days >= 60 {
		days-- // 1900 年闰日不存在
	}
	t := base.AddDate(0, 0, days)
	if frac > 0 {
		t = t.Add(time.Duration(math.Round(frac*86400)) * time.Second)
	}
	return t
}
