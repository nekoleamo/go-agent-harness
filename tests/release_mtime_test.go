// release_mtime_test.go：release.sh 的 file_mtime 跨平台取值回归（防第四次复发）。
//
// 2026-12-25 审查 high：`stat -f %m || stat -c %Y` 兜底在 GNU 上死代码——
// GNU 的 `stat -f` 是 --file-system，`%m` 当第一个文件名（rc=1 但真实文件仍打 6 行
// 文件系统信息到 stdout）→ 命令替换捕获乱码，m 非数字，Linux 上新鲜度门恒 die。
// 这里不从源码文本断言（会被等价改写绕过），而是真的把 file_mtime 抠出来用
// 两个平台的 stat 假实现跑一遍。
package tests

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func extractFileMtime(t *testing.T) string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("..", "scripts", "release.sh"))
	if err != nil {
		t.Fatalf("读 scripts/release.sh: %v", err)
	}
	m := regexp.MustCompile(`(?s)file_mtime\(\) \{.*?\n\}`).Find(src)
	if m == nil {
		t.Fatal("scripts/release.sh 里找不到 file_mtime()")
	}
	return string(m)
}

func runFileMtime(t *testing.T, shim, file string) string {
	t.Helper()
	dir := t.TempDir()
	fn := filepath.Join(dir, "fn.sh")
	if err := os.WriteFile(fn, []byte(extractFileMtime(t)), 0o644); err != nil {
		t.Fatal(err)
	}
	shimDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shimDir, "stat"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", `source "$1"; file_mtime "$2"`, "_", fn, file)
	cmd.Env = append(os.Environ(), "PATH="+shimDir+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("file_mtime 执行失败: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestReleaseFileMtimeCrossPlatform(t *testing.T) {
	target := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	const want = "1700000000"

	// GNU coreutils：-c %Y 正常；-f %m 会把 %m 当文件名报错（rc=1）且仍往 stdout 打文件系统信息
	gnu := `#!/bin/sh
if [ "$1" = "-c" ] && [ "$2" = "%Y" ]; then echo 1700000000; exit 0; fi
if [ "$1" = "-f" ]; then
  echo "stat: cannot statx '%m': No such file or directory" >&2
  echo "  File: \"$3\""
  echo "    ID: 1000001 Namelen: 255 Type: apfs"
  exit 1
fi
exit 1
`
	if got := runFileMtime(t, gnu, target); got != want {
		t.Fatalf("GNU stat 下 file_mtime 应得 %q，得 %q（跨行乱码=命令替换捕获了 -f 的副作用）", want, got)
	}

	// BSD/macOS：-f %m 正常；-c 非法选项直接失败
	bsd := `#!/bin/sh
if [ "$1" = "-f" ] && [ "$2" = "%m" ]; then echo 1700000000; exit 0; fi
echo "stat: illegal option -- c" >&2
exit 1
`
	if got := runFileMtime(t, bsd, target); got != want {
		t.Fatalf("BSD stat 下 file_mtime 应得 %q，得 %q", want, got)
	}

	// 两端都失败：回退 0（而不是空串——空串会被当 0 比较）
	broken := "#!/bin/sh\nexit 1\n"
	if got := runFileMtime(t, broken, target); got != "0" {
		t.Fatalf("stat 全失败时应回退 0，得 %q", got)
	}
}
