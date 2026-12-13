// base.go:内嵌的**恒 base 档(零模型)**纪律的落地点。
//
// 为什么要把这件事写成一个函数,而不是"配好就行":
// mnemo 的 tier 表里 `doc-vector` 是 Kind:Model 且 Default:true(2026-12-05 才真接上),
// 只要库里/环境里出现 embedding 地址,检索就会去连它 —— 连不上时**静默退回纯 FTS**,
// 这正是 gah 红线里说的"不静默降级"。所以这里不是"配成 base",而是把模型侧入口
// **显式关死**:地址一律清空,并在打开库时校正一遍(防有人手改了库里的 meta)。
//
// 不写"未配则降级"的运行时分支:base 档根本不启用向量路,没有降级可言。
package memostore

import (
	"os"
	"strings"

	"github.com/nekoleamo/mnemo/mnemoapi"
)

// mnemoEnvPrefix mnemo 所有旋钮的环境变量前缀。
//
// 为什么按前缀清而不是逐名列举(2026-12-13):以前只清 7 个名字,而 mnemo 的旋钮在这一年长出了
// `MNEMO_TIER`(`tier.Resolve` 优先于库 meta)、`MNEMO_RERANK_URL`(+ `..._REMOTE`)、
// `MNEMO_CAP_*`、`MNEMO_DOC_*`、`MNEMO_NOTE_REL_KINDS` 等 —— 每加一个,逐名清单就漏一格;
// 漏掉的表现是内嵌召回悄悄走 pro/重排路径,**既不报错也不在界面上看得出**。
// 内嵌 gah 的记忆面就是零模型/零网络:这些旋钮属于独立的 mnemo CLI,进到本进程只会改变
// 我们承诺过的行为。按前缀清是唯一不会随对端版本漂移的口径。
//
// 代价写清楚:这是**进程级**清理,于是会话里跑的 shell 工具也看不到这些变量(本来清的 7 个
// 名字就是这个语义)。本机实测(2026-12-13):用户 shell 里常年带着
// `MNEMO_RERANK_URL=http://127.0.0.1:18202/rerank` 与 `MNEMO_DB=…` —— 前者在旧名单下
// **会直接进到 gah 进程**;只要库/环境里出现 pro 档,内嵌召回就会去连它。
const mnemoEnvPrefix = "MNEMO_"

// modelMetaKeys 库内 meta 表里与模型侧有关的三项(mnemo 的 modelcfg key 名)。
// 只清这三项:它们一旦非空就说明"有人想接模型"。
//
// 为什么不按前缀清 meta:meta 里还驻着 schema 版本、`index_slim` 这类**结构标记**,
// 一括子清空会破坏库本身。模型侧的写入面就那么几个键,清它们才是对的粒度。
var modelMetaKeys = []string{"embed_url", "embed_model", "embed_key_env"}

// tierMetaKey 库内档位键(`tier.Resolve` 读档顺序 = env `MNEMO_TIER` → 本键 → 默认 base)。
// env 侧已按前缀清掉,这里还要把库里那个钉回 base:有人用 mnemo CLI 对同一份库开过 pro,
// 键就会留在库里。
const tierMetaKey = "tier"

// EnforceBase 把模型侧入口关死(幂等):
//   - 清掉进程环境里所有 `MNEMO_*` 旋钮(先于任何召回调用);
//   - 清掉库 meta 里的 embed_* 三项、把 tier 钉回 base(防手改库)。
//
// 返回被清掉的变量名(空 = 本来干净),便于启动时打一行告警:这不该静默发生。
func EnforceBase(st *Store) ([]string, error) {
	var cleared []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if !strings.HasPrefix(k, mnemoEnvPrefix) {
			continue
		}
		cleared = append(cleared, k)
		if err := os.Unsetenv(k); err != nil {
			return cleared, err
		}
	}
	if st == nil || st.ro {
		return cleared, nil
	}
	for _, k := range modelMetaKeys {
		v, err := st.db.MetaGet(k)
		if err != nil {
			return cleared, err
		}
		if v != "" {
			cleared = append(cleared, "meta:"+k)
			if err := st.db.MetaSet(k, ""); err != nil {
				return cleared, err
			}
		}
	}
	v, err := st.db.MetaGet(tierMetaKey)
	if err != nil {
		return cleared, err
	}
	if v != "base" {
		cleared = append(cleared, "meta:"+tierMetaKey+"="+v)
		if err := st.db.MetaSet(tierMetaKey, "base"); err != nil {
			return cleared, err
		}
	}
	return cleared, nil
}

// ZeroModel 报告当前是否处于零模型状态(契约测试与诊断面板用)。
func ZeroModel(st *Store) (ok bool, dirty []string) {
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, mnemoEnvPrefix) {
			dirty = append(dirty, "env:"+k)
		}
	}
	if st != nil && !st.ro {
		for _, k := range modelMetaKeys {
			if v, err := st.db.MetaGet(k); err == nil && v != "" {
				dirty = append(dirty, "meta:"+k)
			}
		}
		if v, err := st.db.MetaGet(tierMetaKey); err == nil && v != "base" {
			dirty = append(dirty, "meta:"+tierMetaKey+"="+v)
		}
	}
	return len(dirty) == 0, dirty
}

// Slim 一次把会话库整成内嵌口径:瘦身索引(去 events_trgm)+ 零模型。
func Slim(st *Store) error {
	if st == nil || st.ro {
		return ErrReadOnly
	}
	if err := mnemoapi.SlimIndex(st.db); err != nil {
		return err
	}
	_, err := EnforceBase(st)
	return err
}
