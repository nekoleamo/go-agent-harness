// internal/ooxml 单测:容器读取层的三道预算、部件读取封顶、content types / rels / 图片尺寸。
//
// 这些是 P3 的公共地基(sheet 读写都要用它),所以钉在包内而不是靠上层 e2e 间接覆盖。
package ooxml

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mkzip 造一个容器;entries 按顺序写入(名字 → 内容)。
func mkzip(t *testing.T, entries [][2]string) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		w, err := zw.Create(e[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "book.zip")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func bigLimit() Limit {
	return Limit{MaxPart: 1 << 20, MaxTotal: 8 << 20, MaxRatio: 1000}
}

const contentTypesXML = `<?xml version="1.0" encoding="UTF-8"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
<Default Extension="xml" ContentType="application/xml"/>
<Override PartName="/xl/workbook.xml" ContentType="application/vnd.ms-excel.sheet.main+xml"/>
</Types>`

const rootRelsXML = `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" Target="https://example.com" TargetMode="External"/>
</Relationships>`

// TestOpenReadAndResolve 基本读取 + content types + 主部件 + 关系(含外部目标)。
func TestOpenReadAndResolve(t *testing.T) {
	p := mkzip(t, [][2]string{
		{"[Content_Types].xml", contentTypesXML},
		{"_rels/.rels", rootRelsXML},
		{"xl/workbook.xml", "<workbook/>"},
	})
	pkg, err := Open(p, bigLimit())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pkg.Close() }()

	if !pkg.Has("/xl/workbook.xml") || pkg.Has("xl/nope.xml") || !pkg.HasPrefix("xl/") {
		t.Fatal("部件存在性判定不对")
	}
	body, err := pkg.ReadAll("xl/workbook.xml")
	if err != nil || string(body) != "<workbook/>" {
		t.Fatalf("读部件: %q %v", body, err)
	}
	// 不存在:显式报错(不返回空内容 —— 那会让上层把"缺件"当"空表")
	if _, err := pkg.ReadAll("xl/nope.xml"); err == nil {
		t.Fatal("缺件应报错")
	}
	if got := pkg.MainPart("xlsx"); got != "xl/workbook.xml" {
		t.Fatalf("主部件应来自 officeDocument 关系: %q", got)
	}
	if got := pkg.PartType("xl/workbook.xml"); !strings.Contains(got, "main+xml") {
		t.Fatalf("Override 优先: %q", got)
	}
	if got := pkg.PartType("word/document.xml"); got != "application/xml" {
		t.Fatalf("Default 按扩展名: %q", got)
	}
	rels := pkg.Rels("")
	if len(rels) != 2 || rels["rId1"].Target != "xl/workbook.xml" {
		t.Fatalf("关系解析: %+v", rels)
	}
	if rels["rId2"].Target != "https://example.com" {
		t.Fatalf("外部目标应原样保留: %+v", rels["rId2"])
	}
	// 缓存:第二次调用拿到同一张表(同一指针语义,内容一致)
	if again := pkg.Rels(""); len(again) != 2 {
		t.Fatalf("关系表应缓存: %+v", again)
	}
	if pkg.Path() != p {
		t.Fatalf("Path: %q", pkg.Path())
	}
}

// TestBudgetRejects 三道预算:单 part / 膨胀比 / 累计。
func TestBudgetRejects(t *testing.T) {
	p := mkzip(t, [][2]string{
		{"[Content_Types].xml", contentTypesXML},
		{"xl/workbook.xml", strings.Repeat("x", 4096)},
	})
	// 单 part 上限:把上限压到 1 KiB
	_, err := Open(p, Limit{MaxPart: 1024, MaxTotal: 1 << 20, MaxRatio: 1000})
	var tl *TooLargeError
	if !errors.As(err, &tl) || !strings.Contains(err.Error(), "单 part 上限") {
		t.Fatalf("单 part 超限应报 TooLargeError: %v", err)
	}
	// 累计上限:两个 part 合计超过总量
	_, err = Open(p, Limit{MaxPart: 1 << 20, MaxTotal: 2048, MaxRatio: 1000})
	if !errors.As(err, &tl) || !strings.Contains(err.Error(), "累计上限") {
		t.Fatalf("累计超限应报 TooLargeError: %v", err)
	}
	// 膨胀比:1 MiB 以上的高压缩部件(重复字符压缩比极大)
	big := strings.Repeat("a", 2<<20)
	p2 := mkzip(t, [][2]string{{"[Content_Types].xml", contentTypesXML}, {"xl/big.bin", big}})
	_, err = Open(p2, Limit{MaxPart: 8 << 20, MaxTotal: 32 << 20, MaxRatio: 2})
	if !errors.As(err, &tl) || !strings.Contains(err.Error(), "膨胀比") {
		t.Fatalf("膨胀比应报 TooLargeError: %v", err)
	}
}

// TestAddWarningDedupeCap 告警去重 + 上限 50。
func TestAddWarningDedupeCap(t *testing.T) {
	pkg := &Package{}
	pkg.AddWarning("同一个")
	pkg.AddWarning("同一个")
	if len(pkg.Warnings) != 1 {
		t.Fatalf("重复告警应去重: %v", pkg.Warnings)
	}
	for i := 0; i < 60; i++ {
		pkg.AddWarning(fmt.Sprintf("w%d", i))
	}
	if len(pkg.Warnings) != 50 {
		t.Fatalf("告警上限 50,got %d", len(pkg.Warnings))
	}
}

// TestImageDimsMissing 图片部件不存在/不是图片:报错而非瞎猜尺寸。
func TestImageDimsMissing(t *testing.T) {
	p := mkzip(t, [][2]string{{"[Content_Types].xml", contentTypesXML}, {"word/media/x.txt", "not an image"}})
	pkg, err := Open(p, bigLimit())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pkg.Close() }()
	if _, _, err := pkg.ImageDims("word/media/none.png"); err == nil {
		t.Fatal("缺件应报错")
	}
	if _, _, err := pkg.ImageDims("word/media/x.txt"); err == nil {
		t.Fatal("非图片应报错")
	}
}

// TestOpenMissingFile 不是 zip / 文件不存在:显式报错。
func TestOpenMissingFile(t *testing.T) {
	if _, err := Open(filepath.Join(t.TempDir(), "nope.docx"), bigLimit()); err == nil {
		t.Fatal("不存在应报错")
	}
	bad := filepath.Join(t.TempDir(), "bad.docx")
	if err := os.WriteFile(bad, []byte("not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(bad, bigLimit()); err == nil {
		t.Fatal("坏 zip 应报错")
	}
}
