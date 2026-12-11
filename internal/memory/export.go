// export.go:结论层的**可读导出**(P4-4h 的 /memory export)。
//
// 范围纪律(D14,别在这里放宽):导出只含 **gah 结论层** —— user.md + projects/<key>.md。
// 不含 mnemo.db 的历史语料(笔记/事实/页):那些是"从旧库搬来的语料",一旦混进导出物,
// 回流时就再也分不清哪条是自己确认过的结论、哪条是历史档案(export↔回流 立刻失真)。
//
// 形状:一个 markdown 文档,每份记忆文件一节,条目原样(都是人可读可改的行)。
// 为什么不是 json:记忆的价值在于"人可以打开就改";json 会把它变成只能经工具处理的数据。
// 为什么每节带源文件路径:回流时用户要能对上"这条该贴回哪个文件"。
package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ExportDoc 一份导出物的元信息(命令面与桌面端都要显示"导出了多少条、落在哪")。
type ExportDoc struct {
	Markdown string // 正文
	Files    int    // 覆盖了几份记忆文件(用户级 + 项目级)
	Entries  int    // 条目总数
}

// ExportMarkdown 把结论层渲染成一份 markdown(纯读:不写盘、不改任何文件)。
//
// 空条目也照样出节(用户要知道"这个项目还没有记忆"),但总条数为 0 时正文里会明说
// —— 一个只有标题的导出物看起来像"导出失败"。
func ExportMarkdown() (ExportDoc, error) {
	doc := ExportDoc{}
	var sb strings.Builder
	now := time.Now()
	fmt.Fprintf(&sb, "# gah 记忆导出(%s)\n\n", now.Format("2006-01-02 15:04"))
	sb.WriteString("> 范围:gah **结论层**(user.md 与 projects/<项目>.md),不含会话事件与历史语料。\n")
	sb.WriteString("> 每条下面是原样的记忆行;改完可以直接贴回对应文件(路径写在节标题下)。\n\n")

	type section struct {
		title string
		path  string
	}
	sections := []section{{title: "用户级记忆", path: UserPath()}}
	projectsDir := filepath.Join(Dir(), "projects")
	names, err := os.ReadDir(projectsDir)
	if err != nil && !os.IsNotExist(err) {
		return doc, fmt.Errorf("读项目记忆目录 %s: %w", projectsDir, err)
	}
	var projectPaths []string
	for _, e := range names {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		projectPaths = append(projectPaths, filepath.Join(projectsDir, e.Name()))
	}
	sort.Strings(projectPaths) // 稳定顺序:同一份记忆两次导出是同一串字节(便于 diff)
	for _, p := range projectPaths {
		title := "项目记忆:" + strings.TrimSuffix(filepath.Base(p), ".md")
		sections = append(sections, section{title: title, path: p})
	}

	for _, sec := range sections {
		entries, err := Read(sec.path)
		if err != nil {
			return doc, fmt.Errorf("读 %s: %w", sec.path, err)
		}
		doc.Files++
		doc.Entries += len(entries)
		fmt.Fprintf(&sb, "## %s\n\n`%s`\n\n", sec.title, sec.path)
		if len(entries) == 0 {
			sb.WriteString("(还没有条目)\n\n")
			continue
		}
		for _, e := range entries {
			sb.WriteString(FormatLine(e) + "\n")
		}
		sb.WriteString("\n")
	}
	if doc.Entries == 0 {
		sb.WriteString("(结论层目前是空的:先 `/memory add <内容>` 记一条,再导出就有内容了)\n")
	}
	doc.Markdown = sb.String()
	return doc, nil
}

// FormatLine 把一条记忆渲染成导出物里的一行(与记忆文件行的形状一致,便于贴回)。
func FormatLine(e Entry) string {
	line := "- "
	if e.Date != "" {
		line += "[" + e.Date + "] "
	}
	line += e.Content
	var meta []string
	if e.Source != "" {
		meta = append(meta, "来源: 会话 "+e.Source)
	}
	if e.Kind != "" {
		meta = append(meta, "类型: "+e.Kind)
	}
	if e.Confidence > 0 {
		meta = append(meta, fmt.Sprintf("置信: %.2f", e.Confidence))
	}
	if len(meta) > 0 {
		line += "(" + strings.Join(meta, "; ") + ")"
	}
	return line
}

// WriteExport 把导出物写到指定路径(原子写;父目录自动建)。
//
// 为什么让调用方给路径:这是**给人看/给人改**的文件,落点应当由人决定
// (桌面端就是让用户选目录);默认落点由命令面给一个 $GAH_HOME/memory/exports/ 下的时间戳名。
func WriteExport(path string) (ExportDoc, error) {
	doc, err := ExportMarkdown()
	if err != nil {
		return doc, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return doc, fmt.Errorf("建导出目录 %s: %w", filepath.Dir(path), err)
	}
	if err := writeFileAtomic(path, []byte(doc.Markdown)); err != nil {
		return doc, fmt.Errorf("写导出文件 %s: %w", path, err)
	}
	return doc, nil
}

// DefaultExportPath 默认落点:$GAH_HOME/memory/exports/memory-<时间戳>.md。
//
// 放数据根内而不是工作区:导出物是"我的记忆的副本",不该随手落进正在开发的项目目录。
func DefaultExportPath() string {
	return filepath.Join(Dir(), "exports", "memory-"+time.Now().Format("20060102-150405")+".md")
}
