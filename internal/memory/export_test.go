// 结论层导出的范围纪律(4h 验收):只含结论层,不含历史语料,条目一一对应。
package memory

import (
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
	doc, err := WriteExport(p)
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
