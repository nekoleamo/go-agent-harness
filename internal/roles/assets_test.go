// assets_test.go:角色数据条目(templates/ 与 recipes/)的本地写入口径。
//
// 与 rolepack 的分工:那边测"外来的包不落地",这里测"本机写入/读取/枚举"——
// 两条路径必须共用同一套名字校验与上限(否则会出现"包能进、面板存不了"的分裂)。
package roles

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateAssetName(t *testing.T) {
	for _, ok := range []string{"汇总表.xlsx", "a.csv", "notes", "表 1.csv", "a..b"} {
		if err := ValidateAssetName(ok); err != nil {
			t.Fatalf("%q 应合法: %v", ok, err)
		}
	}
	bad := map[string]string{
		"":                      "不能为空",
		".":                     "不能是",
		"..":                    "不能是",
		".hidden":               "不能以点开头",
		"a/b":                   "路径分隔符",
		`a\b`:                   "路径分隔符",
		"trail. ":               "空格结尾",
		"con":                   "保留设备名",
		"x\x01y":                "控制字符",
		strings.Repeat("a", 65): "过长",
	}
	for name, want := range bad {
		err := ValidateAssetName(name)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q 应报 %q,得到 %v", name, want, err)
		}
	}
}

func TestValidateRecipeName(t *testing.T) {
	for _, ok := range []string{"check", "汇总核对", "tie-out"} {
		if err := ValidateRecipeName(ok); err != nil {
			t.Fatalf("%q 应合法: %v", ok, err)
		}
	}
	// 名字里带扩展名:保存时自动加 .star,再带就是 x.star.star(报错而不是静默改成 x)
	if err := ValidateRecipeName("check.star"); err == nil || !strings.Contains(err.Error(), "不要带") {
		t.Fatalf("带扩展名的配方名应被拒: %v", err)
	}
	if err := ValidateRecipeName("bad/name"); err == nil {
		t.Fatal("路径分隔符应被拒")
	}
}

func TestAssetsRoundTrip(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	const id = "alpha"
	if err := os.MkdirAll(Dir(id), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := []byte("PK\x03\x04\x00\x00binary")
	if err := SaveTemplate(id, "汇总表.xlsx", bin); err != nil {
		t.Fatal(err)
	}
	if err := SaveRecipe(id, "check", []byte("def run(ctx):\n    return 1\n")); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadTemplate(id, "汇总表.xlsx"); err != nil || string(got) != string(bin) {
		t.Fatalf("模板读回不一致: %q %v", got, err)
	}
	if got, err := ReadRecipe(id, "check"); err != nil || !strings.Contains(string(got), "def run") {
		t.Fatalf("配方读回不一致: %q %v", got, err)
	}
	// 盘上落的是 <名>.star(协议的一部分:包内条目名与它成对)
	if _, err := os.Stat(filepath.Join(RecipesPath(id), "check.star")); err != nil {
		t.Fatalf("配方应落 check.star: %v", err)
	}
	tpl, err := ListTemplates(id)
	if err != nil || len(tpl) != 1 || tpl[0] != "汇总表.xlsx" {
		t.Fatalf("模板清单: %v %v", tpl, err)
	}
	rec, err := ListRecipes(id)
	if err != nil || len(rec) != 1 || rec[0] != "check" { // 去掉 .star
		t.Fatalf("配方清单: %v %v", rec, err)
	}
	// 目录不存在 = 空清单(不是错误)
	if got, err := ListTemplates("ghost"); err != nil || len(got) != 0 {
		t.Fatalf("不存在的角色应得空清单: %v %v", got, err)
	}
}

func TestAssetsCaps(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	const id = "alpha"
	if err := os.MkdirAll(Dir(id), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := SaveTemplate(id, "big.bin", make([]byte, MaxTemplateBytes+1)); err == nil ||
		!strings.Contains(err.Error(), "超上限") {
		t.Fatalf("模板超限应被拒: %v", err)
	}
	if err := SaveRecipe(id, "big", make([]byte, MaxRecipeBytes+1)); err == nil ||
		!strings.Contains(err.Error(), "超上限") {
		t.Fatalf("配方超限应被拒: %v", err)
	}
	// 名字非法时连盘都不碰(不留半个文件)。
	// 断言必须按**真实落点**写:filepath.Join(Dir(id),"templates","../evil") 会归一成
	// Dir(id)/evil(不是 Path()/evil = Dir(id) 的上一级),以前断言的是错的落点,
	// 于是"删掉名字校验"这条也恒真。
	if err := SaveTemplate(id, "../evil", []byte("x")); err == nil {
		t.Fatal("非法模板名应被拒")
	}
	if _, err := os.Stat(filepath.Join(Dir(id), "evil")); !os.IsNotExist(err) {
		t.Fatalf("非法名字不该落到角色目录: %v", err)
	}
	// 顺带钉住"真的会写"这一侧:合法名要落盘,否则上面的"没落盘"可能只是因为整个函数没跑
	if err := SaveTemplate(id, "ok.txt", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(TemplatesPath(id), "ok.txt")); err != nil {
		t.Fatalf("合法模板应落盘: %v", err)
	}
}

// TestListTemplatesSkipsJunk 清单过滤非法名:一个 .DS_Store 不该让整套导出失败。
// 反向验证(做过):keep 改回恒 true ⇒ 本条红(清单里出现 .DS_Store)。
func TestListTemplatesSkipsJunk(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	if err := os.MkdirAll(Dir("demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := TemplatesPath("demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"ok.md", ".DS_Store"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ListTemplates("demo")
	if err != nil {
		t.Fatalf("ListTemplates: %v", err)
	}
	if len(got) != 1 || got[0] != "ok.md" {
		t.Fatalf("非法名应被跳过,得到 %v", got)
	}
	// 清单里的每一项都必须读得出来(这正是"清单不过滤 ⇒ 导出整包失败"的根因)
	for _, n := range got {
		if _, err := ReadTemplate("demo", n); err != nil {
			t.Fatalf("清单里的 %s 读不出来: %v", n, err)
		}
	}
}

// TestRecipeCaseAndLength 大小写与长度口径一致:能存进去的必须读得回来、列得出来。
func TestRecipeCaseAndLength(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	if err := os.MkdirAll(Dir("demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 大小写后缀的文件不列(过滤口径与裁剪口径同一条)
	dir := RecipesPath("demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x.STAR"), []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	if names, err := ListRecipes("demo"); err != nil || len(names) != 0 {
		t.Fatalf("非 .star 后缀不该进清单: %v err=%v", names, err)
	}
	// 长名字:存得进就必须读得出(以前 60~64 字符能存不能读)
	long := strings.Repeat("a", 60)
	if err := SaveRecipe("demo", long, []byte("body")); err != nil {
		t.Fatalf("存长配方: %v", err)
	}
	if _, err := ReadRecipe("demo", long); err != nil {
		t.Fatalf("存得进却读不回来: %v", err)
	}
	if names, _ := ListRecipes("demo"); len(names) != 1 {
		t.Fatalf("长配方应进清单: %v", names)
	}
}
