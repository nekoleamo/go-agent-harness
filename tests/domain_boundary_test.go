// 三层边界的硬判据（P1-1a，2026-12-11）：L2（通用能力层）代码里**不许出现领域词**。
//
// 为什么必须机器判定：领域词渗回 L2 之后，下一个领域就只能靠改 Go 代码 + 发版来接 ——
// 那正是「新增领域 = 写一个 zip 数据包」这条分层被悄悄吃掉的样子，而它在 code review 里
// 几乎看不见（一个示例名、一句注释、一个夹具表头就够）。软判据（≥2 个领域书面指名）不做
// 机器判定：tools_exclude 黑名单让 L2 工具在角色侧不留引用痕迹，判不了也证不伪。
//
// 扫描范围：core/ sdk/ plugins/ internal/ web/（含 *_test.go —— 夹具里的领域词同样是渗漏）。
// 排除：internal/embed/seed/（L3 数据包本体，领域词本就该在这里）、web/dist/（生成物）、
// 非文本扩展名、> 1 MiB 的文件。判据与词表来源见 docs/ARCHITECTURE_LAYERS.md。
package tests

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// domainWords 领域词表（唯一事实源；新增领域只加不减，并同批在 docs/ARCHITECTURE_LAYERS.md 记一行）。
//
// 收录标准：高辨识度 —— 出现在中性语境里几乎一定是业务词。有通用/技术含义的**不收**：
// 「对账」在这个仓库里被大量当作「核对/对照」用（「逐方法对账」），收了就得改几十条技术注释；
// 「结算」也同理。词表一旦变成「先把通用词都列进来」的噩梦，反而会逼着人绕开它。
var domainWords = []string{
	// 财务
	"对账单", "凭证", "发票", "账期", "借贷", "科目", "分录",
	"利润表", "资产负债表", "现金流量表", "台账", "报销", "报价单",
	// 写作
	"稿费", "投稿",
	// 行政
	"红头", "公文",
}

// scanRoots 参与扫描的 L2 根目录。
// tui 与 web 同属 L2(见 docs/PLUGIN_DEV.md §1),两者都真有源码,所以都扫 ——
// 文档声称"硬判据兜着"的目录必须被真的扫到,否则那条承诺只是文字。
var scanRoots = []string{"core", "sdk", "plugins", "internal", "web", "tui"}

// scanExcludedDir 生成物与 L3 数据包：前者是产物，后者本来就该谈业务。
func scanExcludedDir(rel string) bool {
	rel = filepath.ToSlash(rel)
	return rel == "internal/embed/seed" || strings.HasPrefix(rel, "internal/embed/seed/") ||
		rel == "web/dist" || strings.HasPrefix(rel, "web/dist/")
}

// scanTextExt 只扫文本源码/文档（二进制里 grep 出「偶然字节相等」毫无意义）。
func scanTextExt(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".go", ".md", ".yaml", ".yml", ".json", ".ts", ".vue", ".css", ".html", ".sh", ".txt":
		return true
	}
	return false
}

// TestL2HasNoDomainWords 硬判据：领域词出现在 L2 源码/文档/夹具里即失败。
//
// 反向验证：把 domainWords 临时加一个必然出现的词（如 "func"）→ 本用例必须红；
// 或往 core/ 里写一行含「对账」的注释 → 必须红。
func TestL2HasNoDomainWords(t *testing.T) {
	root := ".."
	var hits []string
	scanned := 0
	for _, dir := range scanRoots {
		base := filepath.Join(root, dir)
		err := filepath.Walk(base, func(path string, fi os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			rel, rerr := filepath.Rel(root, path)
			if rerr != nil {
				return rerr
			}
			rel = filepath.ToSlash(rel)
			if fi.IsDir() {
				if scanExcludedDir(rel) {
					return filepath.SkipDir
				}
				return nil
			}
			if !scanTextExt(path) || fi.Size() > 1<<20 {
				return nil
			}
			raw, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			scanned++
			text := string(raw)
			for _, w := range domainWords {
				if !strings.Contains(text, w) {
					continue
				}
				for i, line := range strings.Split(text, "\n") {
					if strings.Contains(line, w) {
						hits = append(hits, rel+":"+strconv.Itoa(i+1)+" 含领域词「"+w+"」: "+strings.TrimSpace(clipLine(line)))
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("扫描 %s 失败: %v", dir, err)
		}
	}
	// 扫描面本身要有效（目录改名/被排除光了也不该静默变绿）
	if scanned < 200 {
		t.Fatalf("只扫到 %d 个文件，扫描面明显不对（目录是否改名）", scanned)
	}
	if len(hits) > 0 {
		t.Fatalf("L2 出现领域词（%d 处）—— 改成中性示例，或把它做成 L3 角色包；\n"+
			"判据与词表见 docs/ARCHITECTURE_LAYERS.md：\n  %s",
			len(hits), strings.Join(hits, "\n  "))
	}
}

// clipLine 失败信息里截断长行（只看得出在哪、是什么词就够了）。
func clipLine(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= 120 {
		return string(r)
	}
	return string(r[:120]) + "…"
}
