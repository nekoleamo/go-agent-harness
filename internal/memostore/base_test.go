// 零模型 / 索引裁剪的契约测试(4d + 4f)。
//
// 这三条是"允许被人配回去就会退化成静默降级"的地方,所以钉在用例里而不是写在文档里:
// ① 内嵌库没有 events_trgm;② 模型侧变量与库内 meta 一律为空;③ 唯一检索 Mode 是 recall。
package memostore

import (
	"context"
	"os"
	"testing"

	"github.com/nekoleamo/mnemo/mnemoapi"
)

// TestSlimNoTrgm 内嵌库打开后就没有 events_trgm(索引裁剪生效)。
func TestSlimNoTrgm(t *testing.T) {
	st := tStore(t)
	// 探表错误不许被当成"没有 trgm"(mnemo v0.5.11 起 HasTrgm 显式返回错误)
	hasTrgm, err := mnemoapi.HasTrgm(st.db)
	if err != nil {
		t.Fatalf("探 events_trgm 失败: %v", err)
	}
	if hasTrgm {
		t.Fatal("内嵌库不该有 events_trgm(索引裁剪没生效)")
	}
}

// TestZeroModelNoAddresses 零模型:env 与库内 meta 都不许有地址/模型名。
// 反向验证(做过):把 EnforceBase 里的 os.Unsetenv 去掉,并在 Open 前设 MNEMO_EMBED_URL
// ⇒ 本条红;还原转绿。
func TestZeroModelNoAddresses(t *testing.T) {
	// 模拟"环境里被塞了地址":Open 必须把它清掉,而不是带着它去跑检索。
	t.Setenv("MNEMO_EMBED_URL", "http://127.0.0.1:18201")
	t.Setenv("MNEMO_LLM_ENDPOINT", "https://api.example.com/v1")
	st := tStore(t)
	// Open 里已经跑过一遍(开库即成立),所以这里看的是"结果":环境已空、判为零模型。
	if ok, dirty := ZeroModel(st); !ok {
		t.Fatalf("仍非零模型: %v", dirty)
	}
	if v := os.Getenv("MNEMO_EMBED_URL"); v != "" {
		t.Fatalf("环境变量没被清掉: %q", v)
	}
	// 库内 meta 手改也要被校正
	if err := st.db.MetaSet("embed_url", "http://evil.local/v1"); err != nil {
		t.Fatal(err)
	}
	if ok, dirty := ZeroModel(st); ok {
		t.Fatalf("meta 里有地址时不该判为零模型(应报 %v)", dirty)
	}
	cleared, err := EnforceBase(st)
	if err != nil {
		t.Fatal(err)
	}
	if len(cleared) == 0 || cleared[0] != "meta:embed_url" {
		t.Fatalf("EnforceBase 应报告清掉了库内 meta: %v", cleared)
	}
	if ok, dirty := ZeroModel(st); !ok {
		t.Fatalf("EnforceBase 后应回到零模型: %v", dirty)
	}
}

// TestRecallModeIsRecall 检索只走 recall 档(不带 fix/orient 的向量路),且零模型下能出结果。
func TestRecallModeIsRecall(t *testing.T) {
	st := tStore(t)
	if err := st.EnsureSource("gah", ""); err != nil {
		t.Fatal(err)
	}
	now := mnemoapi.NowMS()
	if err := st.UpsertSession(mnemoapi.SessionRow{ID: "sm", SourceID: "gah", StartedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertEvents([]mnemoapi.EventRow{
		{SessionID: "sm", TS: now, Role: "user", Kind: "message", Text: "远程分支怎么重命名"},
	}); err != nil {
		t.Fatal(err)
	}
	// Recall 用的是 mnemoapi.DefaultOptions():Mode 空 = recall(fix/orient 才带向量路)。
	if h, err := st.Recall(context.Background(), "远程分支 重命名", 5); err != nil || len(h) == 0 {
		t.Fatalf("零模型 recall 应能命中: hits=%d err=%v", len(h), err)
	}
}
