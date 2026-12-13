// temp_home_test.go:可重试清理的临时数据根(Windows 上的句柄噪声与功能断言解耦)。
package tests

import (
	"os"
	"testing"
	"time"
)

// retryHome 返回一个临时数据根,清理时**重试**删除。
//
// 为什么不用 t.TempDir:Windows 上偶发「memory/mnemo.db 仍被某个句柄持有」——
// 2026-12-13 发布 CI 实测:同一份代码 test-windows(amd64) 红、test-windows-arm64 绿,
// 且**所有功能断言都已跑完**,红的只是 TempDir 的 RemoveAll。删不掉不该把功能用例判红;
// 但也不该静默 —— 重试 ~3s 仍失败时把路径打进日志,提示去真机抓持有者。
//
// 已知边界:这只是把「清理噪声」与「真缺功能」分开,**没有**证明句柄一定被释放干净。
// 要收敛它得在 Windows 真机上用 handle.exe / Process Explorer 看是谁持有;在那之前
// 这条日志就是线索(出现即说明有一处 Close 没走到)。
func retryHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "gah-home-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 30; i++ {
			if err := os.RemoveAll(dir); err == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Logf("数据根清理失败(Windows 句柄未释放?需真机确认):%s", dir)
	})
	return dir
}
