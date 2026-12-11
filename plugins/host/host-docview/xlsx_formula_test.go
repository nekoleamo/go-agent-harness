// 公式缺缓存值的端到端单测(P3-3b 拆包后留在 root:它要走 Service 预览链路)。
package hostdocview

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// TestXLSXFormulaWithoutCacheWarns 有 <f> 但没有 <v>:必须**告警 + 可见占位**,不能静默空。
// 对账场景下"少一行却不报错"比报错更贵。
//
// 反向验证:去掉 </c> 分支里的 hasFormula 判定 ⇒ 本用例红(告警缺失、单元格变空串)。
func TestXLSXFormulaWithoutCacheWarns(t *testing.T) {
	s, dir := newSvc(t, Budget{})
	p := filepath.Join(dir, "formula.xlsx")
	data := zipParts(t, map[string][]byte{
		"[Content_Types].xml":        []byte(xlsxContentTypes),
		"_rels/.rels":                []byte(xlsxRootRels),
		"xl/workbook.xml":            []byte(xlsxWorkbook),
		"xl/_rels/workbook.xml.rels": []byte(xlsxWorkbookRels),
		"xl/worksheets/sheet1.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>
<row r="1"><c r="A1" t="inlineStr"><is><t>项目</t></is></c><c r="B1" t="inlineStr"><is><t>值</t></is></c></row>
<row r="2"><c r="A2" t="inlineStr"><is><t>合计</t></is></c><c r="B2"><f>SUM(B3:B9)</f></c></row>
<row r="3"><c r="A3" t="inlineStr"><is><t>明细</t></is></c><c r="B3"><v>10</v></c></row>
</sheetData></worksheet>`),
		"xl/worksheets/sheet2.xml": []byte(xlsxSheet2),
	})
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	v := preview(t, s, p)
	var tbl *sdk.DocBlock
	for i := range v.Blocks {
		if v.Blocks[i].Kind == sdk.DocBlockTable {
			tbl = &v.Blocks[i]
			break
		}
	}
	if tbl == nil {
		t.Fatal("缺少表格块")
	}
	if got := tbl.Rows[1][1].Text; got != "(公式无缓存值)" {
		t.Fatalf("公式缺缓存值应给可见占位,got %q", got)
	}
	joined := strings.Join(v.Warnings, "\n")
	if !strings.Contains(joined, "有公式但没有缓存值") || !strings.Contains(joined, "B2") {
		t.Fatalf("应有指到 B2 的告警:%v", v.Warnings)
	}
}
