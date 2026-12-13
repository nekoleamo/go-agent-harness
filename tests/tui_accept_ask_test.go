// A-1 条目 16(S-P0-2 异步提问 + 问题栈)的 pty 真机验收:
// 一轮里模型**并行**提两个问题 → 状态栏「待答 2」、两问都在会话流;答第一问后自动切第二问;
// 全部答完「待答」段消失(以 `/answer` 无参的「当前没有待答提问」为判据 —— 消失类判定不走累计原始流)。
package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTUIAcceptTwoQuestionsStack(t *testing.T) {
	bin, env, _, _ := tuiAcceptSetup(t)
	root := probeDataDir(t, bin)
	cfg := filepath.Join(root, "config")
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	writeAcceptFile(t, cfg, "patch-accq.yaml", `entries:
  - id: llm-openai-compat
    enabled: false
  - id: llm-mock
    enabled: true
    data:
      script: '[{"tools":[{"name":"ask_user_question","args":"{\"prompt\":\"聚合第一问?\",\"options\":[{\"value\":\"甲\",\"desc\":\"选项甲\"}]}"},{"name":"ask_user_question","args":"{\"prompt\":\"聚合第二问?\",\"options\":[{\"value\":\"乙\",\"desc\":\"选项乙\"}]}"}]},{"text":"两问都已作答。"}]'
`)
	writeAcceptFile(t, cfg, "profile-accq.yaml",
		"name: accq\nbundles:\n  - base\n  - tui\n  - confirm-fusion\npatches:\n  - patch-accq.yaml\n")

	s := newTuiSess(t, bin, env, "--profile", "accq")
	defer s.quit()
	if !s.boot() {
		t.Fatal("首帧未就绪")
	}
	s.send("两个问题\r")
	// 两问共存的判据**不看状态栏计数**:该段长度随可达状态变化(1 条无数字、2 条起带数字),
	// 窄 pty 折行 + 差分重绘会把 `待答 2` 拆到两处 —— 2026-09-28 CI 实测(v0.1.8 后一次纯文档
	// 提交的 `test` job 就红在这里)格子里面只剩 `❓ 待答(Esc 退出作答)` 与隔行的 `2(Esc 退出作答)`,
	// 字面断言与 raw 都会假阴,等 45s 也等不到。计数的**拼法**由 `tui.TestStatusLineQuestionsSegment`
	// 在进程内确定性覆盖;这里只留行为链:两问都进会话流 → 两次 /answer 后回合收尾 →
	// 无参 /answer 报“没有待答提问”(若栈丢了第一问,它的作答永远不会回来,回合收不了尾)。
	for _, q := range []string{"聚合第一问", "聚合第二问"} {
		if !s.waitRaw(q, 45*time.Second) {
			t.Fatalf("条目 16:提问 %q 未进入会话流", q)
		}
	}
	if line := s.statusLineWith("待答"); line != "" {
		t.Logf("诊断:状态栏待答段读作 %q(不作断言)", stripANSI(line))
	} else {
		t.Logf("诊断:待答段未在屏幕格子里成形(折行/差分重绘,不作断言)")
	}

	// 逐问作答(栈序:栈首 = 最早到达)。
	// 不用固定 sleep(全仓并行时 1200ms 不够 —— 2026-12-13 实测该用例 2/2 红、单跑绿):
	// 按命令自己的回执推进 —— 每发一次 `/answer 1` 等原始流里「已作答」条数 +1。
	for i := 1; i <= 2; i++ {
		before := strings.Count(s.rawText(), "已作答")
		s.send("/answer 1\r")
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) && strings.Count(s.rawText(), "已作答") <= before {
			time.Sleep(80 * time.Millisecond)
		}
		if got := strings.Count(s.rawText(), "已作答"); got <= before {
			t.Fatalf("第 %d 次作答未被受理(原始流无新回执);尾段 %q", i, stripANSI(tailS(s.rawText(), 500)))
		}
	}
	if !s.waitRawSlow("两问都已作答", 60*time.Second) {
		t.Fatalf("条目 16:两问答完后回合未收尾(第二问未被接上);尾段 %q", stripANSI(tailS(s.rawText(), 500)))
	}
	if !s.waitIdleSlow(t, 30*time.Second) {
		t.Errorf("条目 16:作答后回合未回到空闲")
	}
	// 待答段消失的**实时**判据:命令面读数(状态栏旧帧会留残影,不能拿屏幕 Contains 判消失)
	s.send("/answer\r")
	if !s.waitRawSlow("当前没有待答提问", 15*time.Second) {
		t.Errorf("条目 16:答完后待答栈未清空")
	}
}
