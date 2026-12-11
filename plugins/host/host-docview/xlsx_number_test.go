// xlsx 数值保真(P3-3a):四类单元格读出字符串与源文件**逐字一致**(除了去掉多余尾零 /
// 科学计数展开这两个"纯展示等价"的变换)。
//
// 反向验证:把 xlsxFormatNumber 改回 strconv.ParseFloat + FormatFloat(f,6)(本批之前的行为)
// ⇒ 19 位数字与长小数两条必红(这正是"差一分钱"的来源)。
package hostdocview

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

func TestXLSXNumberFidelity(t *testing.T) {
	st := &xlsxStyles{dateXf: map[int]bool{1: true}, percentXf: map[int]bool{2: true}}
	cases := []struct {
		name, raw string
		xf        int
		want      string
	}{
		// ① 19 位数字:float64 只有 53 位有效位,旧实现会变成 …800
		{"19 位整数", "1234567890123456789", 0, "1234567890123456789"},
		{"18 位订单号带前导", "100000000000000001", 0, "100000000000000001"},
		// ② 长小数:旧实现 FormatFloat(f,6) 只留 6 位
		{"长小数", "0.1234567890123456789", 0, "0.1234567890123456789"},
		{"高精度单价", "12345.6789012345678901", 0, "12345.6789012345678901"},
		// ③ 科学计数:展开成普通十进制,数值一分不差
		{"科学计数整数", "1.234567890123456789E+18", 0, "1234567890123456789"},
		{"科学计数小数", "1.5E-7", 0, "0.00000015"},
		// ④ 日期序列号:按 xf 判定仍是日期(值走 float64 够用,量级小)
		{"日期序列", "44927", 1, "2023-01-01 00:00:00"},
		{"日期带时刻", "44927.5", 1, "2023-01-01 12:00:00"},
		// 既有口径不许回退
		{"百分比", "0.125", 2, "12.50%"},
		{"整数", "7", 0, "7"},
		{"尾零", "0.100000", 0, "0.1"},
		{"负数", "-0.0010", 0, "-0.001"},
		{"非数值原样", "abc", 0, "abc"},
		{"空", "", 0, ""},
	}
	for _, c := range cases {
		if got := xlsxFormatNumber(c.raw, c.xf, st); got != c.want {
			t.Fatalf("%s: xlsxFormatNumber(%q,%d) = %q, want %q", c.name, c.raw, c.xf, got, c.want)
		}
	}
}

// TestRenderDecimalExact 直接钉住十进制渲染(不经浮点)。
func TestRenderDecimalExact(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"0.1", "0.1"},
		{"0.30000000000000004", "0.30000000000000004"}, // 浮点加法的产物也要原样读出
		{"-12.340000", "-12.34"},
		{"1e3", "1000"},
		{"2.5E-3", "0.0025"},
	} {
		r, ok := decimalRat(c.in)
		if !ok {
			t.Fatalf("%q 应能解析", c.in)
		}
		if got := renderDecimal(r); got != c.want {
			t.Fatalf("renderDecimal(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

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
