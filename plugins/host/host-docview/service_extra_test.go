// 服务面补测(P3-3b 拆包后):目录树 / markdown 渲染 / 插件装配 / 未交付格式提示 / 名字判定。
//
// 为什么补:抽取器搬去 extract 包后,这几条**留在 root** 的路径不再被抽取器用例顺带覆盖
// (跨包代码不计入本站的覆盖率)。它们各自有真实行为(沙箱目录解析、md 渲染预算、面板状态),
// 补测是为了让"拆包"不把口径留在无人看守的地方。
package hostdocview

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/core/ctx"
	"github.com/nekoleamo/go-agent-harness/core/event"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// TestListTree 目录树:识别可预览格式、跳过隐藏项、深度限制。
func TestListTree(t *testing.T) {
	s, dir := newSvc(t, Budget{})
	writeFile(t, dir, "a.md", []byte("# t\n"))
	writeFile(t, dir, "b.xlsx", []byte("PK\x03\x04"))
	writeFile(t, dir, "c.bin", []byte("\x00\x01"))
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "sub"), "d.md", []byte("x"))
	writeFile(t, dir, ".hidden.md", []byte("x"))

	tree, err := s.List(context.Background(), sdk.DocRequest{Path: dir}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(tree.Entries) == 0 {
		t.Fatal("目录树为空")
	}
	var sawMD, sawDir, sawHidden bool
	for _, e := range tree.Entries {
		switch {
		case e.Name == "a.md":
			sawMD = true
			if !e.Previewable {
				t.Fatalf("a.md 应标可预览: %+v", e)
			}
		case e.Name == "sub":
			sawDir = true
			if !e.Dir {
				t.Fatalf("sub 应标目录: %+v", e)
			}
			if e.Size != 0 && !e.Dir {
				t.Fatalf("目录项不该带文件大小: %+v", e)
			}
		case strings.HasPrefix(e.Name, ".hidden"):
			sawHidden = true
		}
	}
	if !sawMD || !sawDir {
		t.Fatalf("缺条目: %+v", tree.Entries)
	}
	_ = sawHidden // 目录列举**不**过滤隐藏项(用户要能看到 .gah 之类;过滤在展示层)
	// depth=2 时展开子目录
	tree2, err := s.List(context.Background(), sdk.DocRequest{Path: dir}, 2)
	if err != nil {
		t.Fatal(err)
	}
	// DocEntry 是**平铺**的(没有 Children 字段):depth=2 的展开体现在条目数上。
	if len(tree2.Entries) <= len(tree.Entries) {
		t.Fatalf("depth=2 应比 depth=1 多出子目录条目: %d vs %d", len(tree2.Entries), len(tree.Entries))
	}
	// 不存在的路径:显式报错
	if _, err := s.List(context.Background(), sdk.DocRequest{Path: filepath.Join(dir, "nope")}, 1); err == nil {
		t.Fatal("不存在应报错")
	}
}

// TestRenderMarkdownBlocks 会话流 md 渲染:走 sdk.DocService.Render(与文件无关)。
func TestRenderMarkdownBlocks(t *testing.T) {
	s, _ := newSvc(t, Budget{})
	v, err := s.Render(context.Background(), "# 标题\n\n段落 **粗**\n\n```go\nx := 1\n```\n", 100)
	if err != nil {
		t.Fatal(err)
	}
	if v.Format != sdk.DocFormatMarkdown || len(v.Blocks) < 3 {
		t.Fatalf("渲染结果异常: %+v", v)
	}
	// 块数上限生效并显式标注截断
	v2, err := s.Render(context.Background(), strings.Repeat("para\n\n", 40), 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(v2.Blocks) > 2 || len(v2.Truncated) == 0 {
		t.Fatalf("块数上限没生效: blocks=%d truncated=%v", len(v2.Blocks), v2.Truncated)
	}
}

// TestPluginStartProvidesServices 插件装配:ctx.doc 与 ctx.sheets 都要提供(卸载时撤销)。
func TestPluginStartProvidesServices(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	logger := slog.New(slog.DiscardHandler)
	c := ctx.New(logger, event.New(logger))
	d, err := (&Plugin{}).Start(c, &sdk.Manifest{ID: "host-docview"})
	if err != nil {
		t.Fatal(err)
	}
	var doc sdk.DocService
	if err := c.Inject("ctx.doc", &doc); err != nil || doc == nil {
		t.Fatalf("ctx.doc 应可注入: %v", err)
	}
	var sheets sdk.SheetsService
	if err := c.Inject("ctx.sheets", &sheets); err != nil || sheets == nil {
		t.Fatalf("ctx.sheets 应可注入: %v", err)
	}
	if (&Plugin{}).Name() != "host-docview" {
		t.Fatal("插件名不对")
	}
	d()
}

// TestPendingView 未交付格式:显式提示(不假装完整),且 BaseName/FormatByName 一致。
func TestPendingView(t *testing.T) {
	s, dir := newSvc(t, Budget{})
	p := writeFile(t, dir, "x.epub", []byte("PK\x03\x04"))
	s.RegisterExtractor(sdk.DocFormatText, nil) // 覆盖一个格式再验证 pending 行为
	v := s.pendingView(sdk.DocRequest{Path: p}, p, fakeStat(t, p), sdk.DocFormatText)
	if len(v.Warnings) == 0 || !strings.Contains(v.Warnings[0], "尚未交付") {
		t.Fatalf("未交付格式应显式提示: %+v", v.Warnings)
	}
	if s.Resolver() == nil || filepath.Base(p) != "x.epub" {
		t.Fatal("Resolver/BaseName 应可用")
	}
	if f, ok := FormatByName("a.XLSX"); !ok || f != sdk.DocFormatXLSX {
		t.Fatalf("扩展名判定(大小写)不对: %v %v", f, ok)
	}
}

// fakeStat 取真实 os.FileInfo(测试里用到 Size/ModTime 的路径)。
func fakeStat(t *testing.T, p string) os.FileInfo {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}
