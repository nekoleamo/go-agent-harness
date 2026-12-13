// extract_entry_test.go:拆包后的**直接**用例(P5a 回归,2026-12-13)。
//
// 为什么要有它:5346 行抽取实现搬进本包后,继承来的 9 个用例仍留在父包
// (plugins/host/host-docview)经 Service 间接执行 —— `go test` 不给依赖包插桩,
// 父包跑得再多也不算到本包,本包实测只有 2.8%,而棘轮只挂在父包 72 上。
// 这里补本包直测(表抽取 + 多表 + 错误面),并把本包登记进棘轮表
// (scripts/coverage-check.sh),以后本包回退会被门逮住。
package extract

import (
	"archive/zip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/plugins/host/host-docview/budget"
	"github.com/nekoleamo/go-agent-harness/plugins/host/host-docview/render"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// stubHost 抽取器视角的最小宿主(budget 默认、资产返回假 ID、无外部转换器)。
type stubHost struct{}

func (stubHost) Budget() budget.Budget                       { return budget.Default() }
func (stubHost) RegisterAsset(abs, part, mime string) string { return "asset:" + part }
func (stubHost) RegisterFileAsset(doc, abs, mime string) string {
	return "file-asset:" + filepath.Base(abs)
}
func (stubHost) Conv() *render.Converter                  { return nil }
func (stubHost) ResolvePath(string, bool) (string, error) { return "", os.ErrNotExist }

// writeZip 按「部件名 → 文本」写一份 OOXML 容器到临时目录(确定性夹具,不入库二进制)。
func writeZip(t *testing.T, name string, parts map[string]string) (string, os.FileInfo) {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for k, v := range parts {
		w, err := zw.Create(k)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return p, fi
}

const xlsxSheet1 = `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
<sheetData>
<row r="1"><c r="A1" t="inlineStr"><is><t>项目</t></is></c><c r="B1" t="inlineStr"><is><t>金额</t></is></c></row>
<row r="2"><c r="A2" t="inlineStr"><is><t>差旅</t></is></c><c r="B2"><v>12.5</v></c></row>
<row r="3"><c r="A3" t="inlineStr"><is><t>合计</t></is></c><c r="B3"><v>12.5</v></c></row>
</sheetData></worksheet>`

// TestXLSXSheetsAndTable 表抽取直测:工作表清单 + 块模型里的表格(表头/数值标记/多表提示)。
func TestXLSXSheetsAndTable(t *testing.T) {
	p, fi := writeZip(t, "t.xlsx", map[string]string{
		"[Content_Types].xml": `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`,
		"xl/workbook.xml": `<?xml version="1.0" encoding="UTF-8"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
<sheets><sheet name="汇总" sheetId="1" r:id="rId1"/><sheet name="明细" sheetId="2" r:id="rId2"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet2.xml"/>
</Relationships>`,
		"xl/worksheets/sheet1.xml": xlsxSheet1,
		"xl/worksheets/sheet2.xml": `<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>
<row r="1"><c r="A1" t="inlineStr"><is><t>第二表</t></is></c></row>
</sheetData></worksheet>`,
	})
	v, err := XLSX(context.Background(), stubHost{}, p, fi, sdk.DocRequest{}, sdk.DocFormatXLSX)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sheets) != 2 || v.Sheets[0].Name != "汇总" || v.Sheets[1].Name != "明细" {
		t.Fatalf("工作表清单不对: %+v", v.Sheets)
	}
	if v.Sheets[0].Rows < 3 || v.Sheets[0].Cols < 2 {
		t.Fatalf("工作表行列数应被统计: %+v", v.Sheets[0])
	}
	var tbl *sdk.DocBlock
	for i := range v.Blocks {
		if v.Blocks[i].Kind == sdk.DocBlockTable {
			tbl = &v.Blocks[i]
			break
		}
	}
	if tbl == nil {
		t.Fatalf("应抽出 table 块: %+v", v.Blocks)
	}
	// xlsx 不猜表头(Head 恒空),首行就是数据行;docx 才按首行加粗提升表头。
	if len(tbl.Rows) < 3 || tbl.Rows[0][0].Text != "项目" || tbl.Rows[0][1].Text != "金额" {
		t.Fatalf("首行(表头行)不对: %+v", tbl.Rows)
	}
	if tbl.Rows[1][0].Text != "差旅" || !tbl.Rows[1][1].Numeric {
		t.Fatalf("数据行/数值标记不对: %+v", tbl.Rows[1])
	}
	if !strings.Contains(strings.Join(v.Warnings, "\n"), "2 个工作表") {
		t.Fatalf("多表应提示切换: %v", v.Warnings)
	}

	// 第二张表:req.Sheet 选表后块内容跟着换
	v2, err := XLSX(context.Background(), stubHost{}, p, fi, sdk.DocRequest{Sheet: 1}, sdk.DocFormatXLSX)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(blockText(v2.Blocks), "第二表") {
		t.Fatalf("选表后应是第二表内容: %+v", v2.Blocks)
	}
}

// TestXLSXMissingWorkbook 没有主工作簿部件:显式 ErrDocParse(不静默给空视图)。
func TestXLSXMissingWorkbook(t *testing.T) {
	p, fi := writeZip(t, "bad.xlsx", map[string]string{
		"[Content_Types].xml": `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`,
	})
	if _, err := XLSX(context.Background(), stubHost{}, p, fi, sdk.DocRequest{}, sdk.DocFormatXLSX); !errors.Is(err, sdk.ErrDocParse) {
		t.Fatalf("应报 ErrDocParse,得到 %v", err)
	}
}

func TestDOCXTable(t *testing.T) {
	doc := `<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>
<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>标题一</w:t></w:r></w:p>
<w:tbl>
<w:tr><w:tc><w:p><w:r><w:rPr><w:b/></w:rPr><w:t>项目</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:rPr><w:b/></w:rPr><w:t>金额</w:t></w:r></w:p></w:tc></w:tr>
<w:tr><w:tc><w:p><w:r><w:t>差旅</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>12.5</w:t></w:r></w:p></w:tc></w:tr>
</w:tbl>
<w:p><w:r><w:t>正文段落</w:t></w:r></w:p>
</w:body></w:document>`
	p, fi := writeZip(t, "t.docx", map[string]string{
		"[Content_Types].xml": `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`,
		"word/document.xml":   doc,
	})
	v, err := DOCX(context.Background(), stubHost{}, p, fi, sdk.DocRequest{}, sdk.DocFormatDOCX)
	if err != nil {
		t.Fatal(err)
	}
	var tbl *sdk.DocBlock
	var heading, para bool
	for i := range v.Blocks {
		switch v.Blocks[i].Kind {
		case sdk.DocBlockTable:
			tbl = &v.Blocks[i]
		case sdk.DocBlockHeading:
			heading = strings.Contains(v.Blocks[i].Text, "标题一")
		case sdk.DocBlockParagraph:
			para = strings.Contains(v.Blocks[i].Text, "正文段落")
		}
	}
	if tbl == nil || len(tbl.Head) != 2 || tbl.Head[0] != "项目" {
		t.Fatalf("应抽出 docx 表格与表头: %+v", v.Blocks)
	}
	if len(tbl.Rows) != 1 || tbl.Rows[0][0].Text != "差旅" {
		t.Fatalf("表格数据行不对: %+v", tbl.Rows)
	}
	if !heading || !para {
		t.Fatalf("表格前后的段落/标题不该丢: heading=%v para=%v", heading, para)
	}
}

// TestOpenNotZip 不是 zip:错误原样上报(不 panic、不当地址问题吃掉)。
func TestOpenNotZip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "junk.xlsx")
	if err := os.WriteFile(p, []byte("这不是 zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := XLSX(context.Background(), stubHost{}, p, fi, sdk.DocRequest{}, sdk.DocFormatXLSX); err == nil {
		t.Fatal("非 zip 应报错")
	}
}

// blockText 把块模型里的纯文本/表头/单元格拼起来(断言用)。
func blockText(bs []sdk.DocBlock) string {
	var sb strings.Builder
	for _, b := range bs {
		sb.WriteString(b.Text)
		sb.WriteString(strings.Join(b.Head, " "))
		for _, r := range b.Rows {
			for _, c := range r {
				sb.WriteString(c.Text)
			}
		}
	}
	return sb.String()
}
