// 渲染层单测(P3-3b 拆包后从 service_test.go 搬来):块模型 → 行号化 Markdown、分页、超长行截断。
package render

import (
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/plugins/host/host-docview/budget"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// 行渲染:块模型 → Markdown(表格/标题/代码/图片),并覆盖预算截断标记。
func TestRenderDocTextBlocks(t *testing.T) {
	v := &sdk.DocView{
		Path:   "/x/a.docx",
		Format: sdk.DocFormatDOCX,
		Blocks: []sdk.DocBlock{
			{Kind: sdk.DocBlockHeading, Level: 2, Text: "标题"},
			{Kind: sdk.DocBlockParagraph, Runs: []sdk.DocRun{{Text: "粗", Bold: true}, {Text: "与"}, {Text: "链", Link: "https://e.com"}}},
			{Kind: sdk.DocBlockList, Level: 1, Text: "项"},
			{Kind: sdk.DocBlockTable, Head: []string{"a", "b"}, Rows: [][]sdk.DocCell{{{Text: "1"}, {Text: "2"}}}},
			{Kind: sdk.DocBlockCode, Lang: "go", Text: "x := 1"},
			{Kind: sdk.DocBlockImage, Text: "图", Asset: &sdk.DocAsset{ID: "abc", Name: "i.png"}},
		},
	}
	tx := DocText(v, sdk.DocRequest{}, budget.Default())
	var got []string
	for _, l := range tx.Lines {
		got = append(got, l.Text)
	}
	joined := strings.Join(got, "\n")
	for _, want := range []string{"## 标题", "**粗**与[链](https://e.com)", "- 项", "| a | b |", "```go", "![图](asset:abc)"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("渲染缺少 %q\n%s", want, joined)
		}
	}
	// 单行超限 → 截断标记
	tx2 := DocText(&sdk.DocView{Blocks: []sdk.DocBlock{{Kind: sdk.DocBlockParagraph, Text: strings.Repeat("x", 100)}}},
		sdk.DocRequest{}, budget.Budget{MaxLineChars: 10}.WithDefaults())
	if !tx2.TruncatedByBytes || !strings.Contains(tx2.Lines[0].Text, "已截断") {
		t.Fatalf("超长行应截断标记: %+v", tx2.Lines[0])
	}
}
