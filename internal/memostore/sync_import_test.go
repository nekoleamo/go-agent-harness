// 同步导入(4g):结论层 NDJSON → 本机库,幂等、只读语料、合成问不导。
package memostore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const syncFixture = `{"kind":"note","note":{"project":"proj","kind":"decision","state":"accepted","text":"交付前先跑 sandbox-run.sh 再 go build","created_at":1,"updated_at":2},"origin":"m1","v":1}
{"kind":"fact","fact":{"project":"proj","subject":"memory.db","claim":"库在 gah-data/memory 下","state":"active","built_at":1},"origin":"m1","v":1}
{"kind":"page","page":{"project":"proj","slug":"build","question":"这个项目的构建惯例是什么","content_md":"走 sandbox 再 build","keywords":"构建 惯例","source":"manual","updated_at":3},"origin":"m1","v":1}
{"kind":"query","query":{"q":"合成问不导","session_id":"foreign"},"origin":"m1","v":1}
not-json-at-all
`

func TestImportSyncNDJSON(t *testing.T) {
	st := tStore(t)
	rep, err := st.ImportSyncNDJSON(strings.NewReader(syncFixture))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if rep.Notes != 1 || rep.Facts != 1 || rep.Pages != 1 {
		t.Fatalf("三类各应导入 1 条: %+v", rep)
	}
	if rep.Skipped != 2 { // query + 坏行
		t.Fatalf("合成问与坏行应计为 skipped,得到 %d", rep.Skipped)
	}
	// 导入的笔记能被召回(中文 bigram 走引擎同一份实现)。
	// 注意用"像问题"的长句:引擎对笔记路有一道形状闸(短词/随机串会撞短笔记,
	// `MNEMO_NOTE_GATE` 默认开着),这不属于本包的行为,但用例要按真实用法断言。
	hits, err := st.Recall(context.Background(), "这个项目的构建惯例是什么", 5)
	if err != nil {
		t.Fatalf("Recall: %v", err)
	}
	if len(hits) == 0 {
		t.Fatal("导入后应能召回(notes 参与检索)")
	}
	// 幂等:再导一次全部算 dup
	rep2, err := st.ImportSyncNDJSON(strings.NewReader(syncFixture))
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Notes != 0 || rep2.Facts != 0 || rep2.Pages != 0 {
		t.Fatalf("重复导入不该新增: %+v", rep2)
	}
	if rep2.NotesDup != 1 || rep2.FactsDup != 1 || rep2.PagesDup != 1 {
		t.Fatalf("重复项应计为 dup: %+v", rep2)
	}
	notes, facts, pages, err := st.SyncStats()
	if err != nil || notes != 1 || facts != 1 || pages != 1 {
		t.Fatalf("统计不对: %d/%d/%d err=%v", notes, facts, pages, err)
	}
	// 导入的语料仍是**只读**:写路径被拒
	if err := st.History().Add("proj", "decision", "手写一条"); !strings.Contains(err.Error(), "只读") {
		t.Fatalf("历史语料仍应只读: %v", err)
	}
	// 只读句柄拒绝导入
	ro, err := OpenRead()
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.ImportSyncNDJSON(strings.NewReader(syncFixture)); err == nil {
		t.Fatal("只读句柄应拒绝导入")
	}
}

// TestImportSyncRealExport 用真实导出文件(若存在)跑一遍:总量对得上、耗时可控。
// 环境变量 GAH_E2E_SYNC_FILE 指向 `mnemo sync export` 的产物;没设就跳过。
func TestImportSyncRealExport(t *testing.T) {
	p := os.Getenv("GAH_E2E_SYNC_FILE")
	if p == "" {
		t.Skip("未设置 GAH_E2E_SYNC_FILE")
	}
	f, err := os.Open(p)
	if err != nil {
		t.Skipf("打不开 %s: %v", p, err)
	}
	defer f.Close()
	st := tStore(t)
	rep, err := st.ImportSyncNDJSON(f)
	if err != nil {
		t.Fatalf("导入真实导出: %v", err)
	}
	if rep.Notes == 0 && rep.Facts == 0 && rep.Pages == 0 {
		t.Fatalf("真实导出应导入出内容: %+v", rep)
	}
	t.Logf("导入: %+v;库大小 %d 字节", rep, st.Size())
	if st.Size() > 40<<20 {
		t.Fatalf("导入后库过大(应 ≤ 数十 MiB): %d", st.Size())
	}
	_ = filepath.Join
}
