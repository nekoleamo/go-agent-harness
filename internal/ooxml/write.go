// write.go:OOXML(xlsx)的**最小写出子集**(P3-3c)。
//
// 为什么写在这里而不是插件里:写出与读取共用同一批容器知识(内容类型 / 关系图 / 部件命名),
// 复制一份到插件里迟早两边不一致。读写同包也让"写出来的东西自己的读取器能读回"成为一条
// 便宜的自检(见 write_test.go 的往返用例)。
//
// 支持的子集(**刻意小**,不支持的一律不静默丢 —— 见下):
//   - 字符串(用 inlineStr,不建 sharedStrings:少一个部件、少一类共享状态)
//   - 数值(按**十进制字符串原样写入** <v>,不经 float64 —— 与读侧同一保真口径)
//   - 公式(<f>,可选缓存值 <v>;没有缓存值时明确不写 <v>,打开时由 Excel 重算)
//   - 数字格式(每个单元格一个格式码,自动分配 numFmtId / cellXfs)
//   - 列宽 / 行高
//   - 合并单元格(起点格给 ColSpan/RowSpan,其余格由写出器跳过)
//   - 冻结窗格 / 自动筛选
//
// **不支持的**:图表、图片、条件格式、数据验证、透视表、跨表引用解析、公式求值、样式板
// (字体/边框/填充/对齐)。它们不是"以后再说",而是**写在这里、也写进工具描述**:
// 调用方在请求里提这些要求时,应该得到明确的"不支持",而不是一个看起来成功、打开后却少了
// 东西的文件(那种文件比报错更贵 —— 人是在发给别人之后才发现丢了东西的)。
package ooxml

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Cell 一个单元格。
//
// 三选一的语义(str > num > formula 的优先级见 cellXML):
//   - Text 非空 → 文本单元格(带 Format 时也按文本写);
//   - Number 非空 → 数值单元格(十进制字符串,原样写入,不经 float64);
//   - Formula 非空 → 公式单元格(可带 CachedValue 作缓存值;空则不写 <v>)。
type Cell struct {
	Text        string
	Number      string
	Formula     string
	CachedValue string // 公式的缓存值(十进制字符串;空 = 不写 <v>,由 Excel 打开时重算)
	Format      string // 数字格式码("0.00" / "#,##0" / "yyyy-mm-dd" / "0.00%");空 = General
	ColSpan     int    // 合并列数(1 = 不合并)
	RowSpan     int    // 合并行数(1 = 不合并)
}

// Sheet 一张工作表。
type Sheet struct {
	Name string
	Rows [][]Cell
	// ColWidths 列宽(1-based 列号 → 字符宽度);RowHeights 行高(1-based 行号 → 磅值)。
	ColWidths  map[int]float64
	RowHeights map[int]float64
	// FreezeRow/FreezeCol 冻结的行数/列数(0 = 不冻结)。
	FreezeRow, FreezeCol int
	// AutoFilter 是否给已用区域加自动筛选。
	AutoFilter bool
}

// Workbook 一个工作簿。
type Workbook struct {
	Sheets []Sheet
}

// fixedTime zip 条目的固定时间戳:同一份工作簿写两次必须**逐字节一致**(确定性产物,
// 与 extplugins 那条纪律同源)。用 Excel 的纪元起点,不用"现在"。
var fixedTime = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// WriteXLSX 把工作簿写成 xlsx 字节流。
func WriteXLSX(w io.Writer, wb Workbook) error {
	if len(wb.Sheets) == 0 {
		return fmt.Errorf("工作簿至少要有一张工作表")
	}
	names := map[string]bool{}
	for _, sh := range wb.Sheets {
		if err := validateSheetName(sh.Name); err != nil {
			return err
		}
		if names[sh.Name] {
			return fmt.Errorf("工作表重名:%q", sh.Name)
		}
		names[sh.Name] = true
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	write := func(name string, content []byte) error {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: fixedTime}
		f, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = f.Write(content)
		return err
	}

	styles := newStyleSheet()
	// 先把单元格格式码登记进样式表(顺序稳定:按首次出现),再写各部件。
	for _, sh := range wb.Sheets {
		for _, row := range sh.Rows {
			for _, c := range row {
				styles.xfFor(c.Format)
			}
		}
	}

	parts := []struct {
		name string
		body []byte
	}{
		{"[Content_Types].xml", contentTypesXML(len(wb.Sheets))},
		{"_rels/.rels", rootRelsXML()},
		{"xl/workbook.xml", workbookXML(wb.Sheets)},
		{"xl/_rels/workbook.xml.rels", workbookRelsXML(len(wb.Sheets))},
		{"xl/styles.xml", styles.xmlBytes()},
	}
	for i, sh := range wb.Sheets {
		parts = append(parts, struct {
			name string
			body []byte
		}{fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1), sheetXML(sh, styles)})
	}
	for _, p := range parts {
		if err := write(p.name, p.body); err != nil {
			return fmt.Errorf("写部件 %s 失败: %w", p.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

// validateSheetName Excel 的表名约束:非空、≤31 字符、不含 []:*?/\ 这七个字符。
// 名字不合法时**显式报错** —— Excel 静默改名(或拒绝打开)比报错更难查。
func validateSheetName(name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("工作表名不能为空")
	}
	if len([]rune(name)) > 31 {
		return fmt.Errorf("工作表名过长(≤31 字符):%q", name)
	}
	if strings.ContainsAny(name, `[]:*?/\`) {
		return fmt.Errorf("工作表名不能含 []:*?/\\ 之一:%q", name)
	}
	return nil
}

// styleSheet 最小的样式表:numFmts(自定义格式码)+ cellXfs(每个格式一个 xf)。
type styleSheet struct {
	codes []string       // 自定义数字格式码(按首次出现;索引 +164 = numFmtId)
	ids   map[string]int // 格式码 → cellXfs 下标
}

func newStyleSheet() *styleSheet { return &styleSheet{ids: map[string]int{"": 0}} }

// xfFor 取某格式码的 cellXfs 下标;新格式码就地分配(确定性:按首次出现顺序)。
func (s *styleSheet) xfFor(code string) int {
	if i, ok := s.ids[code]; ok {
		return i
	}
	idx := len(s.ids)
	s.ids[code] = idx
	s.codes = append(s.codes, code)
	return idx
}

// xmlBytes 渲染 styles.xml。
func (s *styleSheet) xmlBytes() []byte {
	var b strings.Builder
	b.WriteString(xml.Header)
	b.WriteString(`<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	if len(s.codes) > 0 {
		b.WriteString(fmt.Sprintf(`<numFmts count="%d">`, len(s.codes)))
		for i, code := range s.codes {
			b.WriteString(fmt.Sprintf(`<numFmt numFmtId="%d" formatCode="%s"/>`, 164+i, xmlEscape(code)))
		}
		b.WriteString(`</numFmts>`)
	}
	// xf 0 = General;其余逐一对到 numFmtId。
	b.WriteString(fmt.Sprintf(`<cellXfs count="%d">`, len(s.ids)))
	b.WriteString(`<xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/>`)
	for i := range s.codes {
		b.WriteString(fmt.Sprintf(`<xf numFmtId="%d" fontId="0" fillId="0" borderId="0" xfId="0" applyNumberFormat="1"/>`, 164+i))
	}
	b.WriteString(`</cellXfs>`)
	b.WriteString(`</styleSheet>`)
	return []byte(b.String())
}

// sheetXML 渲染一张工作表。
func sheetXML(sh Sheet, styles *styleSheet) []byte {
	var b strings.Builder
	b.WriteString(xml.Header)
	b.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)

	// 冻结窗格:必须在 sheetView 里,且 activePane/topLeftCell 要与之一致(否则 Excel 忽略)。
	if sh.FreezeRow > 0 || sh.FreezeCol > 0 {
		xSplit, ySplit := sh.FreezeCol, sh.FreezeRow
		topLeft := cellRef(sh.FreezeRow, sh.FreezeCol)
		pane := `topLeftCell="` + topLeft + `" activePane="bottomRight" state="frozen"`
		if xSplit > 0 && ySplit == 0 {
			pane = `topLeftCell="` + topLeft + `" activePane="topRight" state="frozen"`
		} else if ySplit > 0 && xSplit == 0 {
			pane = `topLeftCell="` + topLeft + `" activePane="bottomLeft" state="frozen"`
		}
		b.WriteString(`<sheetViews><sheetView workbookViewId="0">`)
		b.WriteString(fmt.Sprintf(`<pane xSplit="%d" ySplit="%d" %s/>`, xSplit, ySplit, pane))
		b.WriteString(`</sheetView></sheetViews>`)
	}

	if len(sh.ColWidths) > 0 {
		cols := make([]int, 0, len(sh.ColWidths))
		for c := range sh.ColWidths {
			cols = append(cols, c)
		}
		sort.Ints(cols)
		b.WriteString(`<cols>`)
		for _, c := range cols {
			b.WriteString(fmt.Sprintf(`<col min="%d" max="%d" width="%s" customWidth="1"/>`,
				c, c, trimFloat(sh.ColWidths[c])))
		}
		b.WriteString(`</cols>`)
	}

	b.WriteString(`<sheetData>`)
	merges := make([]string, 0)
	for ri, row := range sh.Rows {
		if len(row) == 0 {
			continue
		}
		if h, ok := sh.RowHeights[ri+1]; ok {
			b.WriteString(fmt.Sprintf(`<row r="%d" ht="%s" customHeight="1">`, ri+1, trimFloat(h)))
		} else {
			b.WriteString(fmt.Sprintf(`<row r="%d">`, ri+1))
		}
		for ci := 0; ci < len(row); ci++ {
			c := row[ci]
			if c.ColSpan > 1 || c.RowSpan > 1 {
				merges = append(merges, mergeRef(ri, ci, c))
			}
			b.WriteString(cellXML(ri, ci, c, styles))
			// 合并区域里被覆盖的格子:跳过(不写空 c,Excel 也认;写了反而多一份噪声)
			if c.ColSpan > 1 {
				ci += c.ColSpan - 1
			}
		}
		b.WriteString(`</row>`)
	}
	b.WriteString(`</sheetData>`)

	if len(merges) > 0 {
		b.WriteString(fmt.Sprintf(`<mergeCells count="%d">`, len(merges)))
		for _, m := range merges {
			b.WriteString(`<mergeCell ref="` + m + `"/>`)
		}
		b.WriteString(`</mergeCells>`)
	}
	if sh.AutoFilter {
		if ref := usedRange(sh); ref != "" {
			b.WriteString(`<autoFilter ref="` + ref + `"/>`)
		}
	}
	b.WriteString(`</worksheet>`)
	return []byte(b.String())
}

// cellXML 渲染一个单元格。
func cellXML(ri, ci int, c Cell, styles *styleSheet) string {
	ref := cellRef(ri, ci)
	sAttr := ""
	if c.Format != "" {
		if idx := styles.xfFor(c.Format); idx > 0 {
			sAttr = fmt.Sprintf(` s="%d"`, idx)
		}
	}
	switch {
	case c.Formula != "":
		// 公式:缓存值可选。**没有缓存值就不写 <v>** —— 写个 0 会让人以为"算出 0"。
		if c.CachedValue != "" {
			return fmt.Sprintf(`<c r="%s"%s><f>%s</f><v>%s</v></c>`, ref, sAttr, xmlEscape(c.Formula), xmlEscape(c.CachedValue))
		}
		return fmt.Sprintf(`<c r="%s"%s><f>%s</f></c>`, ref, sAttr, xmlEscape(c.Formula))
	case c.Number != "":
		// 数值:原样写十进制字符串(不经 float64 —— 19 位数字/长小数在 float64 里会掉精度)
		return fmt.Sprintf(`<c r="%s"%s><v>%s</v></c>`, ref, sAttr, xmlEscape(c.Number))
	case c.Text != "":
		return fmt.Sprintf(`<c r="%s"%s t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`, ref, sAttr, xmlEscape(c.Text))
	}
	return ""
}

// mergeRef 合并区域引用(起点 → 终点)。
func mergeRef(ri, ci int, c Cell) string {
	rs, cs := c.RowSpan, c.ColSpan
	if rs < 1 {
		rs = 1
	}
	if cs < 1 {
		cs = 1
	}
	return cellRef(ri, ci) + ":" + cellRef(ri+rs-1, ci+cs-1)
}

// usedRange 已用区域(自动筛选范围;空表返回空串)。
func usedRange(sh Sheet) string {
	rows := len(sh.Rows)
	if rows == 0 {
		return ""
	}
	cols := 0
	for _, r := range sh.Rows {
		if len(r) > cols {
			cols = len(r)
		}
	}
	if cols == 0 {
		return ""
	}
	return cellRef(0, 0) + ":" + cellRef(rows-1, cols-1)
}

// cellRef 0-based (row, col) → A1 形态。
func cellRef(row, col int) string {
	if row < 0 {
		row = 0
	}
	if col < 0 {
		col = 0
	}
	var b strings.Builder
	n := col + 1
	for n > 0 {
		n--
		b.WriteByte(byte('A' + n%26))
		n /= 26
	}
	// 上面是从低位往高位写的,反转
	s := []byte(b.String())
	for i, j := 0, len(s)-1; i < j; i, j = i+1, j-1 {
		s[i], s[j] = s[j], s[i]
	}
	return string(s) + strconv.Itoa(row+1)
}

// trimFloat 浮点 → 最短十进制(列宽/行高;不输出 12.000000000000002 这种噪声)。
func trimFloat(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// xmlEscape XML 文本转义(标准库的 Escaper 需要 writer,这里只要字符串)。
func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// contentTypesXML [Content_Types].xml。
func contentTypesXML(sheets int) []byte {
	var b strings.Builder
	b.WriteString(xml.Header)
	b.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">`)
	b.WriteString(`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>`)
	b.WriteString(`<Default Extension="xml" ContentType="application/xml"/>`)
	b.WriteString(`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`)
	b.WriteString(`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>`)
	for i := 1; i <= sheets; i++ {
		b.WriteString(fmt.Sprintf(`<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, i))
	}
	b.WriteString(`</Types>`)
	return []byte(b.String())
}

// rootRelsXML 包级关系(→ workbook)。
func rootRelsXML() []byte {
	return []byte(xml.Header + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
		`</Relationships>`)
}

// workbookXML xl/workbook.xml(工作表清单 + 名字)。
func workbookXML(sheets []Sheet) []byte {
	var b strings.Builder
	b.WriteString(xml.Header)
	b.WriteString(`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">`)
	b.WriteString(`<sheets>`)
	for i, sh := range sheets {
		b.WriteString(fmt.Sprintf(`<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, xmlEscape(sh.Name), i+1, i+1))
	}
	b.WriteString(`</sheets></workbook>`)
	return []byte(b.String())
}

// workbookRelsXML xl/_rels/workbook.xml.rels(工作表 + styles)。
func workbookRelsXML(sheets int) []byte {
	var b strings.Builder
	b.WriteString(xml.Header)
	b.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	for i := 1; i <= sheets; i++ {
		b.WriteString(fmt.Sprintf(`<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, i, i))
	}
	b.WriteString(fmt.Sprintf(`<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`, sheets+1))
	b.WriteString(`</Relationships>`)
	return []byte(b.String())
}
