// assets.go:角色的两类「随包数据」条目 —— templates/(模板与主数据)与 recipes/(Starlark 配方)。
//
// 为什么它们属于角色而不是 L2:这两个目录里装的都是**领域内容**(一张空白汇总表、一段
// 「先读表再比两列」的编排)。放在角色包里,换领域就是换 zip,不动 Go 代码(见
// docs/ARCHITECTURE_LAYERS.md 的三层边界)。
//
// 三条纪律(与 AGENTS.md / skills 同款,不另起一套):
//   - 名字即身份:段级禁穿越(不认 `/`、`\`、`.`/`..`、空段、首尾点),长度有上限;
//   - 有上限:templates 单个 4 MiB(二进制允许,但要能整体迁移/备份)、recipes 单个 64 KiB
//     (它们是**代码**,不是数据;比 SKILL.md 同级);
//   - 原子写:同目录临时文件 + rename(与 role.yaml / AGENTS.md 同一实现)。
package roles

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 条目目录名、扩展名与上限。
const (
	// TemplatesDirName 模板/主数据目录(角色目录下)。
	TemplatesDirName = "templates"
	// RecipesDirName Starlark 配方目录(角色目录下)。
	RecipesDirName = "recipes"
	// RecipeExt 配方扩展名(不带点的名字 + 它 = 文件名)。
	RecipeExt = ".star"
	// MaxTemplateBytes 单个模板字节上限(4 MiB):模板是**主数据**(xlsx/docx/csv),
	// 二进制允许 —— 但要能整体打进角色包、随 $GAH_HOME 迁移与备份,所以仍有界。
	MaxTemplateBytes = 4 << 20
	// MaxRecipeBytes 单个配方字节上限(64 KiB):配方是代码,与 SKILL.md 同一档。
	MaxRecipeBytes = 64 << 10
	// maxTemplateNameRunes / maxRecipeNameRunes 名字长度上限(名字会进提示与界面)。
	maxTemplateNameRunes = 64
	maxRecipeNameRunes   = 64
)

// TemplatesPath 角色模板目录。
func TemplatesPath(id string) string { return filepath.Join(Dir(id), TemplatesDirName) }

// RecipesPath 角色配方目录。
func RecipesPath(id string) string { return filepath.Join(Dir(id), RecipesDirName) }

// ValidateAssetName 校验模板名(不吃扩展名规则:模板名可以就是 "汇总表.xlsx" 这种)。
//
// 允许中文/空格:模板名是给人看的、由人起的文件名;不允许的是**路径语义**(分隔符、点段、
// 首尾点/空格 —— Windows 上尾点会被静默吃掉,变成「写得进、查不到」)。
func ValidateAssetName(name string) error {
	switch {
	case name == "":
		return errors.New("名字不能为空")
	case name == "." || name == "..":
		return fmt.Errorf("名字不能是 %q", name)
	case strings.HasPrefix(name, "."):
		return fmt.Errorf("名字不能以点开头(%q)", name)
	case strings.ContainsAny(name, `/\`):
		return fmt.Errorf("名字不能含路径分隔符:%q", name)
	case strings.HasSuffix(name, " "):
		return fmt.Errorf("%q 不能以空格结尾(Windows 上会被静默去掉)", name)
	case len([]rune(name)) > maxTemplateNameRunes:
		return fmt.Errorf("名字过长(%d > %d 个字符):%q", len([]rune(name)), maxTemplateNameRunes, name)
	}
	if strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fmt.Errorf("名字不能含控制字符:%q", name)
	}
	return WindowsNameIssue(name)
}

// ValidateRecipeName 校验配方名(不带 .star 的部分)。
func ValidateRecipeName(name string) error {
	if err := ValidateAssetName(name); err != nil {
		return err
	}
	if len([]rune(name)) > maxRecipeNameRunes {
		return fmt.Errorf("配方名过长(%d > %d 个字符):%q", len([]rune(name)), maxRecipeNameRunes, name)
	}
	if strings.HasSuffix(strings.ToLower(name), RecipeExt) {
		return fmt.Errorf("配方名不要带 %s(保存时自动加):%q", RecipeExt, name)
	}
	return nil
}

// SaveTemplate 写一个模板(名字/上限校验 + 原子写;目录按需创建)。
func SaveTemplate(id, name string, raw []byte) error {
	return saveAsset(id, TemplatesDirName, name, raw, MaxTemplateBytes, ValidateAssetName)
}

// ReadTemplate 读一个模板正文。
func ReadTemplate(id, name string) ([]byte, error) {
	return readAsset(id, TemplatesDirName, name, ValidateAssetName)
}

// SaveRecipe 写一个配方(盘上落 <名>.star)。
func SaveRecipe(id, name string, raw []byte) error {
	if err := ValidateRecipeName(name); err != nil {
		return err
	}
	return saveAsset(id, RecipesDirName, name+RecipeExt, raw, MaxRecipeBytes, nil)
}

// ReadRecipe 读一个配方正文(参数是不带扩展名的名字)。
//
// 校验口径必须与 SaveRecipe **完全一致**(只校验 stem):以前这里拿 name+".star" 去跑
// ValidateAssetName,而它的 64 字符上限算的是含扩展名的整串 —— 于是 60~64 字符的配方名
// 能存进盘、永远读不回来(导出整套随即失败,且报错说的是"名字非法",看着像用户写错了名)。
func ReadRecipe(id, name string) ([]byte, error) {
	if err := ValidateRecipeName(name); err != nil {
		return nil, err
	}
	return readAsset(id, RecipesDirName, name+RecipeExt, nil)
}

// ListTemplates 模板名清单(按名字典序;目录不存在 = 空)。
//
// 过滤掉**非法名**(.DS_Store、以点开头的杂物):listAssets 的注释写的是"坏名字跳过
// 而不是整体报错",而 keep 恒为 true 时,这些杂物会进清单 → 导出时逐个 ReadTemplate
// 撞上 ValidateAssetName 报错 → **整个导出/分享失败**(一个 .DS_Store 打死一套角色包)。
func ListTemplates(id string) ([]string, error) {
	return listAssets(TemplatesPath(id), func(name string) bool { return ValidateAssetName(name) == nil })
}

// ListRecipes 配方名清单(不带 .star,按名字典序)。
func ListRecipes(id string) ([]string, error) {
	// 过滤与裁剪用**同一条**大小写敏感规则:以前"按 ToLower 判后缀、按 TrimSuffix 裁",
	// 于是 foo.STAR 会以 "foo.STAR" 进清单,读的时候又被判"名字不要带 .star",导出整包失败
	// (报错还点了一个用户没起过的名字)。非 .star 后缀的文件本就该跳过。
	names, err := listAssets(RecipesPath(id), func(name string) bool {
		return strings.HasSuffix(name, RecipeExt) && ValidateRecipeName(strings.TrimSuffix(name, RecipeExt)) == nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, strings.TrimSuffix(n, RecipeExt))
	}
	return out, nil
}

// saveAsset 落一个资产文件(上限先查,再原子写 —— 与 role.yaml/AGENTS.md 同一实现)。
func saveAsset(id, dirName, fileName string, raw []byte, limit int, validate func(string) error) error {
	if validate != nil {
		if err := validate(fileName); err != nil {
			return err
		}
	}
	if len(raw) > limit {
		return fmt.Errorf("%s 超上限:%d 字节 > %d 字节", fileName, len(raw), limit)
	}
	dir := filepath.Join(Dir(id), dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, fileName), raw, 0o644)
}

// readAsset 读一个资产文件。
func readAsset(id, dirName, fileName string, validate func(string) error) ([]byte, error) {
	if validate != nil {
		if err := validate(fileName); err != nil {
			return nil, err
		}
	}
	return os.ReadFile(filepath.Join(Dir(id), dirName, fileName))
}

// listAssets 列目录里的条目名(升序;坏名字跳过而不是整体报错 —— 目录里可能有用户手放的杂物)。
func listAssets(dir string, keep func(string) bool) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]string, 0, len(ents))
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !keep(name) {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}
