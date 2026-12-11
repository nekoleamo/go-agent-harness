// xlsx 数值/日期/百分比格式化单测(P3-3b 拆包后从 root 的 extract_ooxml_test.go 搬来)。
package extract

import "testing"

// 日期/百分比/数值格式化表驱动。
func TestXLSXNumberFormatting(t *testing.T) {
	st := &xlsxStyles{dateXf: map[int]bool{1: true}, percentXf: map[int]bool{2: true}}
	cases := []struct {
		raw  string
		xf   int
		want string
	}{
		{"44927", 1, "2023-01-01 00:00:00"},
		{"0.125", 2, "12.50%"},
		{"42.5", 0, "42.5"},
		{"7", 0, "7"},
		{"0.100000", 0, "0.1"},
		{"abc", 0, "abc"},
		{"", 0, ""},
	}
	for _, c := range cases {
		if got := xlsxFormatNumber(c.raw, c.xf, st); got != c.want {
			t.Fatalf("xlsxFormatNumber(%q,%d) = %q, want %q", c.raw, c.xf, got, c.want)
		}
	}
	// 内建/自定义日期格式判定
	if !isDateFormat(14, "") || !isDateFormat(0, "yyyy-mm-dd") || !isDateFormat(0, "hh:mm") {
		t.Fatal("日期格式判定漏判")
	}
	if isDateFormat(0, "0.00") || isDateFormat(0, "#,##0") || isDateFormat(0, `"yyyy"0`) {
		t.Fatal("日期格式判定误判")
	}
	// 1900 假闰日(S/N 60 = 1900-02-29 不存在 → 落 1900-02-28)
	if got := excelSerialToTime(60).Format("2006-01-02"); got != "1900-02-28" {
		t.Fatalf("序列 60 应为 1900-02-28,得 %s", got)
	}
}
