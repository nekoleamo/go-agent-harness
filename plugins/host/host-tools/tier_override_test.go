// 覆盖优先级:配置层(data.core_tools)> catalogue 声明(DeferredTools)。
//
// 2026-12-11 审查的这条("SetDeferred 会 delete(forcedCore) ⇒ 配置层被抵消")在 P1 之后
// 已经不成立 —— 现在的判据在 tierOf 里:**forcedCore 先于 forcedDeferred**,所以
// "catalogue 说按需、用户在 core_tools 点名常驻"的工具仍然是常驻。这条用例把那个先后
// 次序钉住:它既是覆盖关系的唯一判据,也是最容易被"顺手简化"成两行 if 交换的地方。
package hosttools

import (
	"testing"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// TestCoreBeatsDeferred 同一工具既被声明按需、又被配置点名常驻 ⇒ 常驻(进 List)。
// 反向验证(做过):把 tierOf 里 forcedCore 与 forcedDeferred 两段对调 ⇒ 本条红
// (被当成按需且未激活,List 里就没有它了)。
func TestCoreBeatsDeferred(t *testing.T) {
	r := &reg{
		tools:          map[string]sdk.Tool{},
		tier:           map[string]sdk.ToolTier{},
		activated:      map[string]bool{},
		forcedCore:     map[string]bool{"rare": true},
		forcedDeferred: map[string]bool{"rare": true},
	}
	r.Register(fakeTool{name: "rare"})
	found := false
	for _, d := range r.List() {
		if d.Name == "rare" {
			found = true
		}
	}
	if !found {
		t.Fatal("配置层点名常驻应压过按需声明(不该被抵消回按需)")
	}
}
