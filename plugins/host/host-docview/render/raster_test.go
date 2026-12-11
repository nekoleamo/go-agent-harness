// 转换器/光栅单测(P3-3b 拆包后从 converter_test.go 搬来):提示文案、光栅参数与守卫、
// PATH shim 真实执行、沙箱 spec、soffice profile URL。
package render

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nekoleamo/go-agent-harness/internal/kernelsandbox"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// TestConverterHints 探测结果描述(诊断用)。
func TestConverterHints(t *testing.T) {
	c := Converter{soffice: "/x/soffice"}
	h := strings.Join(c.hints(), " | ")
	if !strings.Contains(h, "已检测到 soffice") || !c.Available() || c.Usable() {
		t.Fatalf("探测描述异常: %v", c.hints())
	}
	c.enabled = true
	if !c.Usable() {
		t.Fatal("启用且有工具应可用")
	}
	if e := (Converter{enabled: true}).hints(); !strings.Contains(strings.Join(e, " | "), "未检测到 soffice") {
		t.Fatalf("未安装描述异常: %v", e)
	}
	if _, err := (Converter{}).ConvertToPDF(context.Background(), "/tmp/x.doc", fakeFileInfo{}); err == nil {
		t.Fatal("不可用时应显式报错")
	}
}

// rasterStub 构造可用光栅的转换器(记录调用次数 + 可注入 run 错误)。
func rasterStub(t *testing.T, pngBytes []byte, runErr error) (*Converter, *int) {
	t.Helper()
	calls := 0
	return &Converter{
		rasterOn: true,
		pdftoppm: "/usr/bin/pdftoppm",
		cacheDir: filepath.Join(t.TempDir(), "cache", "doc"),
		run: func(_ context.Context, _ string, args ...string) error {
			calls++
			if runErr != nil {
				return runErr
			}
			// 最后两个参数:输入 PDF 与输出前缀(pdftoppm 追加 .png)
			prefix := args[len(args)-1]
			return os.WriteFile(prefix+".png", pngBytes, 0o644)
		},
	}, &calls
}

func TestConverterRasterPDF(t *testing.T) {
	pngBytes := tinyPNG(t)
	conv, calls := rasterStub(t, pngBytes, nil)
	out, err := conv.RasterPDF(context.Background(), "/tmp/a.pdf", 100, 42, 1, 96)
	if err != nil {
		t.Fatalf("光栅应成功: %v", err)
	}
	if !strings.HasSuffix(out, ".png") || filepath.Dir(out) != filepath.Join(conv.cacheDir, "raster") {
		t.Fatalf("产物应落 cache/doc/raster: %s", out)
	}
	got, err := os.ReadFile(out)
	if err != nil || len(got) != len(pngBytes) {
		t.Fatalf("产物内容异常: %v %d", err, len(got))
	}
	if *calls != 1 {
		t.Fatalf("应只调用一次: %d", *calls)
	}
	// 缓存命中:同源同页同 dpi 不重跑
	if _, err := conv.RasterPDF(context.Background(), "/tmp/a.pdf", 100, 42, 1, 96); err != nil {
		t.Fatal(err)
	}
	if *calls != 1 {
		t.Fatalf("缓存命中不应重跑: %d", *calls)
	}
	// 页/dpi 不同 → 不同产物(重跑)
	if _, err := conv.RasterPDF(context.Background(), "/tmp/a.pdf", 100, 42, 2, 96); err != nil {
		t.Fatal(err)
	}
	if *calls != 2 {
		t.Fatalf("换页应重跑: %d", *calls)
	}
	if _, err := conv.RasterPDF(context.Background(), "/tmp/a.pdf", 100, 42, 2, 150); err != nil {
		t.Fatal(err)
	}
	if *calls != 3 {
		t.Fatalf("换 dpi 应重跑: %d", *calls)
	}
	// 源文件变更(mtime/size)→ 不同缓存名
	if n1, n2 := RasterCacheName("/a.pdf", 1, 1, 1, 96), RasterCacheName("/a.pdf", 1, 2, 1, 96); n1 == n2 {
		t.Fatal("mtime 变化应产生不同光栅缓存名")
	}
}

func TestConverterRasterGuardsAndErrors(t *testing.T) {
	// 未启用 / 未安装 → 显式错误
	if _, err := (Converter{}).RasterPDF(context.Background(), "/tmp/a.pdf", 1, 1, 1, 96); err == nil {
		t.Fatal("未启用应报错")
	}
	off := &Converter{rasterOn: true, pdftoppm: "", cacheDir: t.TempDir()}
	if _, err := off.RasterPDF(context.Background(), "/tmp/a.pdf", 1, 1, 1, 96); err == nil {
		t.Fatal("无 pdftoppm 应报错")
	}
	if off.RasterUsable() {
		t.Fatal("rasterUsable 应为 false")
	}
	// run 失败 → 带上下文错误
	bad, _ := rasterStub(t, nil, errors.New("pdftoppm: boom"))
	if _, err := bad.RasterPDF(context.Background(), "/tmp/a.pdf", 1, 1, 1, 96); err == nil ||
		!strings.Contains(err.Error(), "pdftoppm 光栅失败") {
		t.Fatalf("失败应带上下文: %v", err)
	}
	// DPI 裁剪
	for in, want := range map[int]int{-5: 96, 0: 96, 10: RasterMinDPI, 96: 96, 900: RasterMaxDPI} {
		if got := ClampDPI(in); got != want {
			t.Fatalf("ClampDPI(%d)=%d want %d", in, got, want)
		}
	}
	// 产物超限 → 报错且不留缓存
	big := make([]byte, RasterMaxBytes+1)
	conv, _ := rasterStub(t, big, nil)
	if _, err := conv.RasterPDF(context.Background(), "/tmp/a.pdf", 1, 1, 1, 96); err == nil ||
		!strings.Contains(err.Error(), "过大") {
		t.Fatalf("超限应报错: %v", err)
	}
	ents, _ := os.ReadDir(filepath.Join(conv.cacheDir, "raster"))
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".png") {
			t.Fatalf("超限产物不应留缓存: %s", e.Name())
		}
	}
	// 缓存按龄清理(超期文件被删,新文件保留)
	conv2, _ := rasterStub(t, tinyPNG(t), nil)
	dir := filepath.Join(conv2.cacheDir, "raster")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "old.png")
	if err := os.WriteFile(old, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	conv2.PruneDir(dir)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("超期光栅缓存应被清理")
	}
}

// 条目 77:真 exec 路径(PATH 探测 → 真进程 → argv → 退出码 → 产物发现/缓存落位)。
// 用 PATH 前置**假 soffice** 覆盖,不装 ≈700MB 的 LibreOffice:契约(参数/命名/退出语义)照查。
// 假 soffice = 本测试二进制的复制品(见 converter_shim_test.go)—— 跨平台同一份实现,Windows 不再 skip。
func TestConverterRealExecPATHShim(t *testing.T) {
	shimDir, logFile := t.TempDir(), filepath.Join(t.TempDir(), "argv.log")
	installSofficeShim(t, shimDir)
	writeShimSpec(t, shimDir, shimSpec{Log: logFile})
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	conv := NewConverter(true, t.TempDir())
	if filepath.Dir(conv.soffice) != shimDir {
		t.Fatalf("PATH 探测应命中 shim,得 %q", conv.soffice)
	}
	if !conv.Usable() {
		t.Fatal("探测到 soffice 且启用 → 应 usable")
	}

	dir := t.TempDir()
	src := filepath.Join(dir, "季度报告.docx")
	if err := os.WriteFile(src, []byte("fake docx"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	out, err := conv.ConvertToPDF(context.Background(), src, fi)
	if err != nil {
		t.Fatalf("真 exec 转换应成功: %v", err)
	}
	// ① argv 契约:soffice 的参数形状是硬契约(裸 --convert-to 不带 pdf 会静默转成别的格式)
	argv, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--headless", "--norestore", "--convert-to pdf", "--outdir", src,
		"-env:UserInstallation=file://"} {
		if !strings.Contains(string(argv), want) {
			t.Errorf("argv 应含 %q,实际 %q", want, strings.TrimSpace(string(argv)))
		}
	}
	// ② 缓存落位:产物名 = 派生键(调用方以该路径存在即判命中复用),内容来自转换器
	wantPath := filepath.Join(conv.cacheDir, ConverterCacheName(src, fi))
	if out != wantPath {
		t.Errorf("产物应落在派生缓存路径 %q,得 %q", wantPath, out)
	}
	if st, err := os.Stat(out); err != nil || st.Size() == 0 {
		t.Fatalf("缓存产物应非空:%v", err)
	}
	// ③ 源文件改动 → 键变化(不误用旧缓存)
	fi2, _ := os.Stat(src)
	if err := os.Chtimes(src, fi2.ModTime(), fi2.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	fi3, _ := os.Stat(src)
	if ConverterCacheName(src, fi3) == ConverterCacheName(src, fi) {
		t.Error("源文件 mtime 变化后缓存键应变化")
	}
	// ④ 退出码非 0 → 显式错误(不静默降级)
	writeShimSpec(t, shimDir, shimSpec{Log: logFile, Exit: 3})
	if _, err := conv.ConvertToPDF(context.Background(), src, fi); err == nil ||
		!strings.Contains(err.Error(), "soffice 转换失败") {
		t.Errorf("非 0 退出应显式报错,得 %v", err)
	}
	// ⑤ 失败原因要透出(stderr 尾部进错误文本,否则用户只看到"转换失败"没法排查)
	writeShimSpec(t, shimDir, shimSpec{Log: logFile, Exit: 1, Stderr: "Error: source file could not be loaded"})
	if _, err := conv.ConvertToPDF(context.Background(), src, fi); err == nil ||
		!strings.Contains(err.Error(), "could not be loaded") {
		t.Errorf("转换器 stderr 应透出到错误文本,得 %v", err)
	}
	// ⑥ 退出码 0 但没产出 → 显式错误(不当作成功)
	writeShimSpec(t, shimDir, shimSpec{Log: logFile, SkipProduce: true})
	if _, err := conv.ConvertToPDF(context.Background(), src, fi); err == nil ||
		!strings.Contains(err.Error(), "未产出 PDF") {
		t.Errorf("无产物应显式报错,得 %v", err)
	}
}

// TestConverterSandboxSpec 转换器内核包装的判据(档位/白名单/开关),不依赖平台能力。
func TestConverterSandboxSpec(t *testing.T) {
	sp := ConverterSandboxSpec("/tmp/x-cache")
	if sp.Mode != sdk.SandboxReadOnly {
		t.Errorf("档位应为 read-only(只需写自己缓存),得 %q", sp.Mode)
	}
	if sp.Switch != DocConverterSandboxEnv {
		t.Errorf("关闭开关名应为 %q,得 %q", DocConverterSandboxEnv, sp.Switch)
	}
	if sp.Jail == "" {
		t.Error("缺 jail 锚点 ⇒ Linux 侧整包装会失败")
	}
	if len(sp.RW) == 0 || sp.RW[0] != "/tmp/x-cache" {
		t.Errorf("转换缓存目录必须在白名单首位(它是唯一属于本模块的写落点),得 %v", sp.RW)
	}
	// 显式关闭:不施加(其他四道门由 internal/kernelsandbox 的测试钉住)
	t.Setenv(DocConverterSandboxEnv, "0")
	if pre := ConverterSandboxPrefix("/tmp/x-cache"); len(pre) != 0 {
		t.Errorf("开关置 0 时应不施加,得 %v", pre)
	}
	// darwin 上默认应真的施加(否则就是静默降级);已在内核沙箱内(祖先施加)时按设计放行不施加。
	t.Setenv(DocConverterSandboxEnv, "")
	if runtime.GOOS == "darwin" && !kernelsandbox.Marked() {
		if pre := ConverterSandboxPrefix("/tmp/x-cache"); len(pre) == 0 {
			t.Error("darwin 上未施加内核包装(检查 /usr/bin/sandbox-exec 是否可用)")
		}
	}
}

// TestLoProfileURL -env:UserInstallation 的 URI 形态(Windows 盘符需多一个斜杠)。
func TestLoProfileURL(t *testing.T) {
	if got := LoProfileURL(filepath.Join(string(filepath.Separator), "tmp", "lo")); got != "file:///tmp/lo" {
		t.Errorf("POSIX 形态应为 file:///…,得 %q", got)
	}
	if runtime.GOOS == "windows" {
		if got := LoProfileURL(`C:\Users\x\lo`); got != "file:///C:/Users/x/lo" {
			t.Errorf("Windows 应为 file:///C:/…,得 %q", got)
		}
	}
}

// fakeFileInfo 最小 os.FileInfo 替身(转换器缓存名用它的 Name/Size/ModTime)。
type fakeFileInfo struct {
	name string
	size int64
	mod  time.Time
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return f.size }
func (f fakeFileInfo) Mode() os.FileMode  { return 0o644 }
func (f fakeFileInfo) ModTime() time.Time { return f.mod }
func (f fakeFileInfo) IsDir() bool        { return false }
func (f fakeFileInfo) Sys() any           { return nil }

// tinyPNG 生成最小合法 PNG(2×1,红/蓝),供光栅 stub 写盘。
func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 1))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	img.Set(1, 0, color.RGBA{B: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestConverterCacheNameAndPrune(t *testing.T) {
	home := t.TempDir()
	if got := CacheDirPath(home); got != filepath.Join(home, "cache", "doc") {
		t.Fatalf("缓存目录应派生自 GAH_HOME: %s", got)
	}
	if got := CacheDirPath(""); !strings.HasSuffix(got, filepath.Join("gah-doc-cache")) {
		t.Fatalf("无 GAH_HOME 应退 TempDir: %s", got)
	}
	dir := t.TempDir()
	fi, err := os.Stat(writeFile(t, dir, "名字 with 空格.doc", []byte("x")))
	if err != nil {
		t.Fatal(err)
	}
	name := ConverterCacheName(filepath.Join(dir, "名字 with 空格.doc"), fi)
	if !strings.HasSuffix(name, ".pdf") || strings.ContainsAny(name, " ") || len(name) > 64 {
		t.Fatalf("产物名应安全可读: %q", name)
	}
	// 不同 mtime → 不同产物名(缓存失效正确)
	fi2 := fakeFileInfo{name: fi.Name(), size: fi.Size(), mod: fi.ModTime().Add(time.Second)}
	if ConverterCacheName(filepath.Join(dir, "名字 with 空格.doc"), fi2) == name {
		t.Fatal("mtime 变化应产生不同产物名")
	}
	// 裁剪:超保留期产物被清理,新产物保留
	conv := NewConverterForTest("", dir, nil)
	old := filepath.Join(dir, "old-cache.pdf")
	if err := os.WriteFile(old, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(dir, "fresh-cache.pdf")
	if err := os.WriteFile(fresh, []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	conv.PruneCache()
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("超期缓存应被清理")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("未超期缓存应保留")
	}
}

// writeFile 测试小工具:把内容写到 dir/name 并返回路径。
func writeFile(t *testing.T, dir, name string, raw []byte) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}
