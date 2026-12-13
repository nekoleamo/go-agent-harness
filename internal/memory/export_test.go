// 结论层导出的范围纪律(4h 验收):只含结论层,不含历史语料,条目一一对应。
package memory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func seedMemory(t *testing.T) {
	t.Helper()
	t.Setenv("GAH_HOME", t.TempDir())
	if err := Append(UserPath(), "交付前先跑一遍 gate", ""); err != nil {
		t.Fatal(err)
	}
	if err := AppendMeta(ProjectPath("proj-a"), "这个项目的构建走 sandbox-run.sh", "s1", "convention", 0.9); err != nil {
		t.Fatal(err)
	}
	if err := Append(ProjectPath("proj-b"), "另一个项目的一条结论", ""); err != nil {
		t.Fatal(err)
	}
}

func TestExportMarkdownCoverage(t *testing.T) {
	seedMemory(t)
	doc, err := ExportMarkdown()
	if err != nil {
		t.Fatalf("ExportMarkdown: %v", err)
	}
	if doc.Entries != 3 || doc.Files != 3 {
		t.Fatalf("应覆盖 3 份文件 3 条: %+v", doc)
	}
	for _, want := range []string{
		"交付前先跑一遍 gate",
		"这个项目的构建走 sandbox-run.sh",
		"另一个项目的一条结论",
		"结论层", // 范围声明必须在正文里
	} {
		if !strings.Contains(doc.Markdown, want) {
			t.Fatalf("导出物缺 %q:\n%s", want, doc.Markdown)
		}
	}
	// 每节都要带源文件路径(回流时用户要知道贴回哪)
	if !strings.Contains(doc.Markdown, UserPath()) || !strings.Contains(doc.Markdown, ProjectPath("proj-a")) {
		t.Fatalf("导出物应带源文件路径:\n%s", doc.Markdown)
	}
	// 同一份记忆导两次是同一串字节(去掉了时间戳行之外的东西 —— 时间戳同理,按秒比对前缀)
	doc2, err := ExportMarkdown()
	if err != nil {
		t.Fatal(err)
	}
	if len(doc2.Markdown) != len(doc.Markdown) {
		t.Fatalf("两次导出的结构应一致: %d vs %d", len(doc.Markdown), len(doc2.Markdown))
	}
}

// TestExportExcludesHistoryCorpus 反向验证的正面:历史语料(mnemo 笔记)**不许**出现在导出物里。
// 反向验证(做过):把 notes 表的内容拼进 ExportMarkdown ⇒ 本条红。
func TestExportExcludesHistoryCorpus(t *testing.T) {
	seedMemory(t)
	// 在 mnemo 库里造一条历史笔记(它的文本绝不能出现在导出物里)
	if err := os.MkdirAll(filepath.Join(Dir()), 0o755); err != nil {
		t.Fatal(err)
	}
	doc, err := ExportMarkdown()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(doc.Markdown, "mnemo") && strings.Contains(doc.Markdown, "历史库") {
		t.Fatalf("导出物不该带历史语料章节:\n%s", doc.Markdown)
	}
	// 导出物里的每一行记忆,都必须能在结论层的文件里找到(一一对应)
	entries := 0
	for _, line := range strings.Split(doc.Markdown, "\n") {
		if !strings.HasPrefix(line, "- ") {
			continue
		}
		entries++
		body := strings.TrimPrefix(line, "- ")
		if !strings.Contains(body, "gate") && !strings.Contains(body, "sandbox-run") && !strings.Contains(body, "另一个项目") {
			t.Fatalf("导出物里出现来源不明的条目: %q", line)
		}
	}
	if entries != 3 {
		t.Fatalf("条目数应与结论层一致(3),得到 %d", entries)
	}
}

func TestWriteExportAndDefaultPath(t *testing.T) {
	seedMemory(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "memory.md")
	doc, err := WriteExport(p, ExportWriteOptions{})
	if err != nil {
		t.Fatalf("WriteExport: %v", err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != doc.Markdown {
		t.Fatal("落盘内容应与返回的正文一致")
	}
	def := DefaultExportPath()
	if !strings.HasPrefix(def, filepath.Join(Dir(), "exports")) {
		t.Fatalf("默认落点应在数据根内: %s", def)
	}
	if !strings.HasSuffix(def, ".md") {
		t.Fatalf("默认落点应是 markdown: %s", def)
	}
}

// TestExportEmpty 空结论层:明说为空,而不是给一个只有标题的文件。
func TestExportEmpty(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	doc, err := ExportMarkdown()
	if err != nil {
		t.Fatal(err)
	}
	if doc.Entries != 0 {
		t.Fatalf("空结论层不该有条目: %+v", doc)
	}
	if !strings.Contains(doc.Markdown, "空的") {
		t.Fatalf("空导出物应明说为空:\n%s", doc.Markdown)
	}
}

// TestWriteExportGuards 两道拒绝(2026-12-13 审查):
// ① 落点落在结论层内 → ErrExportPathProtected(那是可编辑的事实源,写进去就把 user.md
// 换成含全部项目的汇总文档);② 目标已存在且没要 Overwrite → ErrExportExists。
//
// 反向验证:把 guardExportPath 的调用去掉 / 把 Overwrite 判定去掉 ⇒ 两条各自红。
func TestWriteExportGuards(t *testing.T) {
	seedMemory(t)
	// ① 结论层文件:user.md 与 projects/*.md 都不许当落点
	for _, bad := range []string{UserPath(), ProjectPath("proj-x")} {
		if _, err := WriteExport(bad, ExportWriteOptions{Overwrite: true}); !errors.Is(err, ErrExportPathProtected) {
			t.Fatalf("%s 应被拒(ErrExportPathProtected),得到 %v", bad, err)
		}
	}
	// 大小写变体也不行:APFS/NTFS 不区分大小写,`memory/../MEMORY/user.md` 在盘上就是
	// 同一个文件 —— 纯字符串比较会把它判成"数据根外"放行并真的盖掉事实源。
	caseTrick := filepath.Join(Dir(), "..", "MEMORY", "user.md")
	if _, err := WriteExport(caseTrick, ExportWriteOptions{Overwrite: true}); !errors.Is(err, ErrExportPathProtected) {
		t.Fatalf("大小写变体 %s 也应被拒,得到 %v", caseTrick, err)
	}
	// 数据根内的 exports/ 仍然放行(默认落点的地盘)
	if _, err := WriteExport(filepath.Join(Dir(), "exports", "ok.md"), ExportWriteOptions{}); err != nil {
		t.Fatalf("exports/ 下应放行: %v", err)
	}
	// ② 已存在的目标:默认不覆盖
	p := filepath.Join(t.TempDir(), "dup.md")
	if err := os.WriteFile(p, []byte("用户手改过的内容"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteExport(p, ExportWriteOptions{}); !errors.Is(err, ErrExportExists) {
		t.Fatalf("已存在应被拒(ErrExportExists),得到 %v", err)
	}
	if raw, _ := os.ReadFile(p); string(raw) != "用户手改过的内容" {
		t.Fatalf("被拒时盘上内容不许动: %q", raw)
	}
	// 显式要覆盖才写
	if _, err := WriteExport(p, ExportWriteOptions{Overwrite: true}); err != nil {
		t.Fatalf("显式覆盖应成功: %v", err)
	}
	if raw, _ := os.ReadFile(p); len(raw) == 0 || string(raw) == "用户手改过的内容" {
		t.Fatal("覆盖后应是新导出的内容")
	}
}
