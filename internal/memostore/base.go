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

	"github.com/nekoleamo/mnemo/mnemoapi"
)

// modelEnvVars 零模型纪律要盯住的环境变量(地址/模型名/key 的变量名;key 本身不在库里)。
var modelEnvVars = []string{
	"MNEMO_EMBED_URL",
	"MNEMO_EMBED_MODEL",
	"MNEMO_EMBED_KEY_ENV",
	"MNEMO_LLM_CMD",
	"MNEMO_LLM_ENDPOINT",
	"MNEMO_LLM_MODEL",
	"MNEMO_LLM_KEY_ENV",
}

// modelMetaKeys 库内 meta 表里与模型侧有关的三项(mnemo 的 modelcfg key 名)。
// 只清这三项:它们一旦非空就说明"有人想接模型"。
var modelMetaKeys = []string{"embed_url", "embed_model", "embed_key_env"}

// EnforceBase 把模型侧入口关死(幂等):
//   - 清掉进程环境里的模型变量(先于任何召回调用);
//   - 清掉库 meta 里的 embed_* 三项(防手改库)。
//
// 返回被清掉的变量名(空 = 本来干净),便于启动时打一行告警:这不该静默发生。
func EnforceBase(st *Store) ([]string, error) {
	var cleared []string
	for _, k := range modelEnvVars {
		if os.Getenv(k) != "" {
			cleared = append(cleared, k)
			if err := os.Unsetenv(k); err != nil {
				return cleared, err
			}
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
	return cleared, nil
}

// ZeroModel 报告当前是否处于零模型状态(契约测试与诊断面板用)。
func ZeroModel(st *Store) (ok bool, dirty []string) {
	for _, k := range modelEnvVars {
		if os.Getenv(k) != "" {
			dirty = append(dirty, "env:"+k)
		}
	}
	if st != nil && !st.ro {
		for _, k := range modelMetaKeys {
			if v, err := st.db.MetaGet(k); err == nil && v != "" {
				dirty = append(dirty, "meta:"+k)
			}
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
