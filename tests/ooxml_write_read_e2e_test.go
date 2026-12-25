// OOXML 写出 → 自家抽取器读回(P3-3c 的端到端判据)。
//
// 为什么这条必须存在:写出侧的单测只能证明"我写出了我期待的 XML";能不能被**读回来**是另一回事
// (rels 名字、inlineStr 形态、styles 的 numFmtId 映射错一个都会让文件"看起来生成了、打开是空的")。
// 这里用 host-docview 的真实抽取链路读回,值与格式逐个比对。
package tests

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/internal/ooxml"
	hostdocview "github.com/nekoleamo/go-agent-harness/plugins/host/host-docview"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

func TestOOXMLWriteThenExtract(t *testing.T) {
	t.Setenv("GAH_HOME", retryHome(t))
	dir := t.TempDir()
	path := filepath.Join(dir, "对账.xlsx")

	wb := ooxml.Workbook{Sheets: []ooxml.Sheet{{
		Name: "对账",
		Rows: [][]ooxml.Cell{
			{{Text: "项目"}, {Text: "本期"}, {Text: "上期"}, {Text: "差额"}},
			{{Text: "收入"}, {Number: "1234567890123456789"}, {Number: "0.1234567890123456789"}, {Number: "-1"}},
			{{Text: "费用"}, {Number: "10.5", Format: "0.00"}, {Number: "10", Format: "0.00"}, {Formula: "B3-C3", CachedValue: "0.5"}},
		},
		FreezeRow:  1,
		AutoFilter: true,
	}}}
	var buf strings.Builder
	if err := ooxml.WriteXLSX(&buf, wb); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(buf.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	s := hostdocview.New(hostdocview.Options{})
	v, err := s.Preview(context.Background(), sdk.DocRequest{Path: path})
	if err != nil {
		t.Fatalf("自家抽取器读不回来: %v", err)
	}
	var rows [][]string
	for _, b := range v.Blocks {
		if b.Kind != sdk.DocBlockTable {
			continue
		}
		for _, r := range b.Rows {
			cells := make([]string, 0, len(r))
			for _, c := range r {
				cells = append(cells, c.Text)
			}
			rows = append(rows, cells)
		}
	}
	if len(rows) < 3 {
		t.Fatalf("读回的行数不对: %+v", rows)
	}
	// 保真:19 位数字与长小数逐字一致(写出没经 float64,读回也没经)
	if got := rows[1][1]; got != "1234567890123456789" {
		t.Fatalf("19 位数字读回变了: %q", got)
	}
	if got := rows[1][2]; got != "0.1234567890123456789" {
		t.Fatalf("长小数读回变了: %q", got)
	}
	// 数字格式:0.00 的 10.5 读回仍是 10.5(去尾零后),不是 "10.500000"
	if got := rows[2][1]; got != "10.5" {
		t.Fatalf("格式单元格读回: %q", got)
	}
	// 公式有缓存值:读回的是缓存值(我们自己的读取器不重算,但也不该空)
	if got := rows[2][3]; got != "0.5" {
		t.Fatalf("公式缓存值读回: %q", got)
	}
}
