// internal/ooxml 写出侧单测(P3-3c)。
//
// 三层验证,由内向外的必要性:
//  1. **往返**:写出来的工作簿用**自己的读取器**(internal/ooxml.Package)能读回,值逐个一致
//     —— 这条最便宜,也最先抓到"部件的 rels 名字写错"这类结构性错误;
//  2. **确定性**:同一份工作簿写两次**逐字节一致**(zip 时间戳固定)—— 差异集比对、指纹、
//     快照测试都依赖它;
//  3. **子集边界**:合并单元格 / 冻结 / 自动筛选 / 列宽行高 / 数字格式 / 公式(有/无缓存值)
//     各自在 XML 里出现,且不支持的东西不会被悄悄"近似"掉。
package ooxml

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"os"
	"strings"
	"testing"
)

// writeFile 测试用小工具(os.WriteFile 的薄封装,避免到处写错误处理)。
func writeFile(path string, raw []byte) error { return os.WriteFile(path, raw, 0o644) }

func sampleWorkbook() Workbook {
	return Workbook{Sheets: []Sheet{{
		Name: "对账",
		Rows: [][]Cell{
			{{Text: "项目"}, {Text: "本期"}, {Text: "上期"}, {Text: "差额"}},
			{{Text: "收入"}, {Number: "1234567890123456789"}, {Number: "0.1234567890123456789"}, {Formula: "B2-C2", CachedValue: "1"}},
			{{Text: "合计"}, {Formula: "SUM(B2:B3)", Format: "#,##0.00"}},
			{{Text: "备注", ColSpan: 3}, {}},
			{{Text: "日期"}, {Number: "44927", Format: "yyyy-mm-dd"}, {Number: "0.125", Format: "0.00%"}},
		},
		ColWidths:  map[int]float64{1: 18, 2: 14},
		RowHeights: map[int]float64{1: 24},
		FreezeRow:  1,
		FreezeCol:  0,
		AutoFilter: true,
	}}}
}

// TestWriteDeterministic 同一份工作簿写两次逐字节一致(zip 时间戳固定)。
func TestWriteDeterministic(t *testing.T) {
	var a, b bytes.Buffer
	if err := WriteXLSX(&a, sampleWorkbook()); err != nil {
		t.Fatal(err)
	}
	if err := WriteXLSX(&b, sampleWorkbook()); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatalf("两次写出不一致(%d vs %d 字节):zip 时间戳或部件顺序不稳", a.Len(), b.Len())
	}
}

// TestWritePartsAndUnzip 结构:必需的部件齐全,且能作为 zip 打开。
func TestWritePartsAndUnzip(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteXLSX(&buf, sampleWorkbook()); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("不是合法 zip: %v", err)
	}
	got := map[string]bool{}
	for _, f := range zr.File {
		got[f.Name] = true
	}
	for _, want := range []string{
		"[Content_Types].xml", "_rels/.rels", "xl/workbook.xml",
		"xl/_rels/workbook.xml.rels", "xl/styles.xml", "xl/worksheets/sheet1.xml",
	} {
		if !got[want] {
			t.Fatalf("缺部件 %s(有 %v)", want, got)
		}
	}
}

// TestWriteRoundTripThroughPackage 写 → 用容器层读回:workbook 关系、工作表内容都在。
func TestWriteRoundTripThroughPackage(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/out.xlsx"
	var buf bytes.Buffer
	if err := WriteXLSX(&buf, sampleWorkbook()); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(p, buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	pkg, err := Open(p, Limit{MaxPart: 1 << 20, MaxTotal: 8 << 20, MaxRatio: 1000})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pkg.Close() }()

	if got := pkg.MainPart("xlsx"); got != "xl/workbook.xml" {
		t.Fatalf("主部件应来自 officeDocument 关系: %q", got)
	}
	// workbook.xml 里有表名,关系表指到 sheet1
	wbXML, err := pkg.ReadAll("xl/workbook.xml")
	if err != nil || !strings.Contains(string(wbXML), `name="对账"`) {
		t.Fatalf("workbook.xml 缺表名:%s %v", wbXML, err)
	}
	rels := pkg.Rels("xl/workbook.xml")
	found := false
	for _, r := range rels {
		if strings.HasSuffix(r.Type, "/worksheet") && r.Target == "xl/worksheets/sheet1.xml" {
			found = true
		}
	}
	if !found {
		t.Fatalf("工作表关系缺失/目标不对: %+v", rels)
	}
	sh, err := pkg.ReadAll("xl/worksheets/sheet1.xml")
	if err != nil {
		t.Fatal(err)
	}
	// 保真:19 位数字与长小数**原样**出现在 <v> 里(不经 float64)
	for _, want := range []string{"1234567890123456789", "0.1234567890123456789", "<f>SUM(B2:B3)</f>"} {
		if !strings.Contains(string(sh), want) {
			t.Fatalf("工作表 XML 缺 %q:\n%s", want, sh)
		}
	}
	// 子集:合并 / 冻结 / 自动筛选 / 列宽 / 行高 / 数字格式样式
	for _, want := range []string{"<mergeCells", `ref="A4:C4"`, `<pane`, "state=\"frozen\"", "<autoFilter", `width="18"`, `ht="24"`, `s="1"`} {
		if !strings.Contains(string(sh), want) {
			t.Fatalf("工作表 XML 缺 %q:\n%s", want, sh)
		}
	}
	// styles.xml 里有自定义格式码(百分比与千分位)
	st, err := pkg.ReadAll("xl/styles.xml")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"#,##0.00", "yyyy-mm-dd", "0.00%"} {
		if !strings.Contains(string(st), want) {
			t.Fatalf("styles.xml 缺格式码 %q:\n%s", want, st)
		}
	}
}

// TestWriteFormulaWithoutCache 公式无缓存值:**不写 <v>**(写 0 会被当成"算出来 0")。
func TestWriteFormulaWithoutCache(t *testing.T) {
	var buf bytes.Buffer
	wb := Workbook{Sheets: []Sheet{{Name: "s", Rows: [][]Cell{{{Formula: "SUM(A1:A9)"}}}}}}
	if err := WriteXLSX(&buf, wb); err != nil {
		t.Fatal(err)
	}
	doc := sheetBody(t, buf.Bytes())
	if strings.Contains(doc, "<v>") {
		t.Fatalf("无缓存值时不该写 <v>:\n%s", doc)
	}
	if !strings.Contains(doc, "<f>SUM(A1:A9)</f>") {
		t.Fatalf("公式应保留:\n%s", doc)
	}
}

// TestWriteRejectsBadSheetName 表名不合法:显式报错(Excel 会静默改名,那更难查)。
func TestWriteRejectsBadSheetName(t *testing.T) {
	for _, name := range []string{"", "  ", strings.Repeat("长", 32), "a[b", "a:b", "a/b", `a\b`} {
		var buf bytes.Buffer
		if err := WriteXLSX(&buf, Workbook{Sheets: []Sheet{{Name: name}}}); err == nil {
			t.Fatalf("表名 %q 应被拒绝", name)
		}
	}
	// 重名:同一本工作簿里两张同名表也拒
	var buf bytes.Buffer
	if err := WriteXLSX(&buf, Workbook{Sheets: []Sheet{{Name: "a"}, {Name: "a"}}}); err == nil {
		t.Fatal("重名表应被拒绝")
	}
	// 空工作簿:拒绝而不是产出一个打不开的文件
	if err := WriteXLSX(&buf, Workbook{}); err == nil {
		t.Fatal("空工作簿应被拒绝")
	}
}

// TestWriteXMLEscapes 文本里的 XML 特殊字符要转义(否则文件打不开)。
func TestWriteXMLEscapes(t *testing.T) {
	var buf bytes.Buffer
	wb := Workbook{Sheets: []Sheet{{Name: "s", Rows: [][]Cell{{{Text: `a<b & "c" > d`}}}}}}
	if err := WriteXLSX(&buf, wb); err != nil {
		t.Fatal(err)
	}
	doc := sheetBody(t, buf.Bytes())
	if strings.Contains(doc, "a<b") {
		t.Fatalf("文本未转义:\n%s", doc)
	}
	if !strings.Contains(doc, "a&lt;b &amp;") {
		t.Fatalf("转义形态不对:\n%s", doc)
	}
	// 转义后仍是合法 XML(能被标准解码器解析)
	if err := xml.Unmarshal([]byte(doc), new(any)); err != nil {
		t.Fatalf("工作表不是合法 XML: %v", err)
	}
}

// sheetBody 取出写出的 sheet1.xml 正文。
func sheetBody(t *testing.T, raw []byte) string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		if f.Name != "xl/worksheets/sheet1.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rc.Close() }()
		b, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	t.Fatal("缺 sheet1.xml")
	return ""
}
