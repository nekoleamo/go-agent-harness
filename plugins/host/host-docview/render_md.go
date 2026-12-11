// render_md.go:markdown 文本 → 块模型(会话流 md 渲染的入口,DocService.Render 的实现)。
//
// 留在插件包而不是 extract:它是 DocService 的方法(要 Service 的预算与生命周期),
// 而 extract 面向"文件 → 视图"。两件事分开后,extract 可以只依赖 5 个方法的 Host 接口。
package hostdocview

import (
	"context"
	"fmt"

	"github.com/nekoleamo/go-agent-harness/plugins/host/host-docview/extract"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// Render 把 markdown 文本直接转为块模型(会话流 md 渲染;不触碰文件系统)。
func (s *Service) Render(_ context.Context, text string, maxBlocks int) (*sdk.DocView, error) {
	raw := []byte(text)
	if int64(len(raw)) > s.budget.MaxPreviewBytes {
		raw = extract.TrimPartialRune(raw[:s.budget.MaxPreviewBytes])
	}
	m := extract.MarkdownWalk(s, "", raw, sdk.DocRequest{})
	if maxBlocks <= 0 {
		maxBlocks = s.budget.MaxBlocks
	}
	v := &sdk.DocView{Format: sdk.DocFormatMarkdown, Blocks: m.Blocks, Warnings: m.Warns}
	if len(v.Blocks) > maxBlocks {
		v.Truncated = append(v.Truncated, fmt.Sprintf("blocks:%d/%d", maxBlocks, len(m.Blocks)))
		v.Blocks = v.Blocks[:maxBlocks]
	}
	return v, nil
}
