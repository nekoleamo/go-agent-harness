// 领域包自洽性契约（P1-1c，2026-12-11）。
//
// 三道闸（对齐 docs/PRESET_SKILLS.md 的预置角色契约）：
//  1. 声明的 skills 必须存在 —— 由 internal/embed/preset_roles_test.go 的
//     TestPresetRoleSkillsResolve 兜着（预置内容侧，逐条解析到角色自己的私有技能）；
//  2. recipes/<名>.star 必须能在 tool-workflow 的**同一套语法选项**下解析通过（不实跑副作用）——
//     本文件的 TestSeedRoleRecipesParse；
//  3. templates 必须在上限内，且包里带的东西（模板/配方）能被 rolepack 原样带走 ——
//     TestSeedRoleTemplatesWithinCap + TestDomainPackWithoutGoCode。
//
// 为什么这三件事要成契约而不是"写文档提醒":角色包是**用户/第三方**产出的数据，坏一个配方
// 的表现是"切到那个角色、让它按配方干活，结果报语法错"—— 那时用户已经在用了。预置内容
// 出错则对所有用户生效。
package tests

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nekoleamo/go-agent-harness/internal/embed"
	"github.com/nekoleamo/go-agent-harness/internal/rolepack"
	"github.com/nekoleamo/go-agent-harness/internal/roles"
	"github.com/nekoleamo/go-agent-harness/internal/skills"
	"github.com/nekoleamo/go-agent-harness/plugins/tool/tool-workflow"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// seedRoleDirs 预置角色目录清单（embed 里的 seed/roles/<id>）。
func seedRoleDirs(t *testing.T) []string {
	t.Helper()
	ents, err := fs.ReadDir(embed.Seed, "seed/roles")
	if err != nil {
		t.Fatalf("读 seed/roles 失败: %v", err)
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	if len(out) == 0 {
		t.Fatal("seed 里一个预置角色都没有")
	}
	return out
}

// TestSeedRoleRecipesParse 预置角色带的每个配方都必须能解析（语法闸）。
func TestSeedRoleRecipesParse(t *testing.T) {
	checked := 0
	for _, id := range seedRoleDirs(t) {
		dir := "seed/roles/" + id + "/" + roles.RecipesDirName
		ents, err := fs.ReadDir(embed.Seed, dir)
		if err != nil {
			continue // 没配方的角色是常态（本阶段只有少数几个领域包带样例）
		}
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), roles.RecipeExt) {
				continue
			}
			raw, err := embed.Seed.ReadFile(dir + "/" + e.Name())
			if err != nil {
				t.Fatalf("%s/%s 读取失败: %v", id, e.Name(), err)
			}
			if err := toolworkflow.CheckScript(string(raw), e.Name()); err != nil {
				t.Fatalf("预置角色 %s 的配方不合法: %v", id, err)
			}
			checked++
		}
	}
	t.Logf("已校验 %d 个预置配方", checked)
}

// TestSeedRoleTemplatesWithinCap 预置模板必须在本机写入的上限内（否则"包里能进、面板存不了"）。
func TestSeedRoleTemplatesWithinCap(t *testing.T) {
	checked := 0
	for _, id := range seedRoleDirs(t) {
		dir := "seed/roles/" + id + "/" + roles.TemplatesDirName
		ents, err := fs.ReadDir(embed.Seed, dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if e.IsDir() {
				continue
			}
			if err := roles.ValidateAssetName(e.Name()); err != nil {
				t.Fatalf("预置角色 %s 的模板名不合法: %v", id, err)
			}
			info, err := fs.Stat(embed.Seed, dir+"/"+e.Name())
			if err != nil {
				t.Fatal(err)
			}
			if info.Size() > roles.MaxTemplateBytes {
				t.Fatalf("预置角色 %s 的模板 %s 超上限: %d > %d", id, e.Name(), info.Size(), roles.MaxTemplateBytes)
			}
			checked++
		}
	}
	t.Logf("已校验 %d 个预置模板", checked)
}

// TestDomainPackWithoutGoCode 「定制不动代码」的判据：造一个**只含数据**的领域包 zip
// （role.yaml + AGENTS.md + skills + templates + recipes，零 Go 代码），导入后角色可用、
// 模板能读、配方能读到且能解析。
func TestDomainPackWithoutGoCode(t *testing.T) {
	t.Setenv("GAH_HOME", t.TempDir())
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	add("gah-role.json", `{"format":"gah-role","version":1,"id":"tech-writer2","name":"写作包","exported_at":"2026-12-11T00:00:00Z"}`)
	add("role.yaml", "name: 写作包\nidentity: 你负责把素材整理成稿。\ndescription: 写作领域样例包\nskills:\n  - outline\n")
	add("AGENTS.md", "先列提纲,再写正文。\n")
	add("skills/outline/SKILL.md", "---\nname: outline\ndescription: 列提纲\n---\n\n## 步骤\n1. 读素材\n")
	add("templates/稿纸.md", "# 标题\n\n## 正文\n")
	add("recipes/assemble.star", "outline = file_read(path='templates/稿纸.md')\nresult = outline\n")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	res, err := rolepack.Import(buf.Bytes(), rolepack.ImportOptions{})
	if err != nil {
		t.Fatalf("纯数据领域包应能导入: %v", err)
	}
	if res.ID != "tech-writer2" {
		t.Fatalf("落点: %+v", res)
	}
	if len(res.Templates) != 1 || len(res.Recipes) != 1 || len(res.Skills) != 1 {
		t.Fatalf("回执应带上三类内容: %+v", res)
	}

	// 角色可用:定义读得回来，私有技能可见
	st := roles.Store{}
	spec, err := st.Get("tech-writer2")
	if err != nil {
		t.Fatalf("导入后角色应可读: %v", err)
	}
	if !strings.Contains(strings.Join(spec.OwnSkills, ","), "outline") {
		t.Fatalf("私有技能没被认出: %+v", spec.OwnSkills)
	}
	// 模板能读（二进制/文本同一入口）
	if b, err := roles.ReadTemplate("tech-writer2", "稿纸.md"); err != nil || !strings.Contains(string(b), "正文") {
		t.Fatalf("模板读不回来: %q %v", b, err)
	}
	// 配方能读到，且能过语法闸
	recipe, err := roles.ReadRecipe("tech-writer2", "assemble")
	if err != nil {
		t.Fatalf("配方读不回来: %v", err)
	}
	if err := toolworkflow.CheckScript(string(recipe), "assemble.star"); err != nil {
		t.Fatalf("配方解析失败: %v", err)
	}
	// 盘上确实落在角色目录里（便携纪律:随 $GAH_HOME 迁移）
	for _, p := range []string{
		filepath.Join(roles.RecipesPath("tech-writer2"), "assemble"+roles.RecipeExt),
		filepath.Join(roles.TemplatesPath("tech-writer2"), "稿纸.md"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("应落在角色目录里: %s (%v)", p, err)
		}
	}
}

// TestDeclaredSkillsMustExist 领域包自洽性第一闸：role.yaml 里声明的技能名必须解析得到
// （角色自己的私有技能，或共享技能库）。预置内容侧由 internal/embed 的同名契约兜着，
// 这里对**导入进来的包**再验一次 —— 导入是外部数据的入口，坏 graft 更可能出现在这里。
func TestDeclaredSkillsMustExist(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GAH_HOME", home)
	// 共享技能库放一个，私有技能由包带一个
	if err := skills.Shared().Write("shared-skill", "---\nname: shared-skill\ndescription: 共享\n---\n\n正文\n", false); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	add("gah-role.json", `{"format":"gah-role","version":1,"id":"pkg-role","name":"包角色","exported_at":"2026-12-11T00:00:00Z"}`)
	add("role.yaml", "name: 包角色\nidentity: 你是包角色。\nskills:\n  - own-skill\n  - shared-skill\n")
	add("skills/own-skill/SKILL.md", "---\nname: own-skill\ndescription: 私有\n---\n\n正文\n")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := rolepack.Import(buf.Bytes(), rolepack.ImportOptions{}); err != nil {
		t.Fatalf("两条技能都能解析到时应导入成功: %v", err)
	}

	// 反向：声明了一个不存在的技能 → 自洽性检查必须报出来（用户不该在切换角色后才发现）
	st := roles.Store{}
	spec, err := st.Get("pkg-role")
	if err != nil {
		t.Fatal(err)
	}
	spec.Skills = append(spec.Skills, "ghost-skill")
	if err := st.Save(spec); err != nil {
		t.Fatal(err)
	}
	missing := missingSkills(t, spec)
	if len(missing) != 1 || missing[0] != "ghost-skill" {
		t.Fatalf("悬空挂载应被点名: %v", missing)
	}
}

// missingSkills 返回声明的技能里**本机解析不到**的那些：既不在角色自己的私有技能里，
// 也不在共享技能库里（Library.Exists 就是 host-roles 判可见性用的那个入口）。
func missingSkills(t *testing.T, spec sdk.RoleSpec) []string {
	t.Helper()
	have := map[string]bool{}
	for _, n := range spec.OwnSkills {
		have[n] = true
	}
	var out []string
	for _, want := range spec.Skills {
		if have[want] || skills.Shared().Exists(want) {
			continue
		}
		out = append(out, want)
	}
	return out
}
