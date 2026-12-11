// size_guard_test.go:docview 的文件规模闸(P3-3b)。
//
// 背景:这个包一度是 8000+ 行、单文件 836 行的"什么都做"的大包。P3 要给它加写侧
// (OOXML 写出 / sheet_* 工具)与 Starlark 表格 API —— 在 800 行的文件尾部继续加,最后
// 没人能一眼看完一个文件。约束写进测试:非测试文件**逐个 ≤ 800 行**,超了就拆。
//
// 为什么钉文件而不是钉包:包的边界由"它是不是同一个能力"决定(过度拆包会让 internal
// 依赖网变复杂);真正让改动变难的是**单文件读不完**。这条闸只管后者,且它可执行。
package hostdocview

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// maxGoFileLines 单个非测试 .go 文件的行数上限。
const maxGoFileLines = 800

func TestGoFileSizeUnderLimit(t *testing.T) {
	// 覆盖本包与全部子包(budget / extract / render / pdfium):拆包之后闸要跟着走,
	// 否则"新文件全塞进子包"会让这条闸静默失效。
	roots := []string{".", "budget", "extract", "render", "pdfium"}
	for _, dir := range roots {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("%s: %v", dir, err)
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Count(string(raw), "\n") + 1
			if lines > maxGoFileLines {
				t.Errorf("%s/%s 有 %d 行(上限 %d):按「读 / 写 / 渲染 / 预算」拆出去,别在这条尾部继续加",
					dir, name, lines, maxGoFileLines)
			}
		}
	}
}
