// host.go:extract 包对宿主的**窄接口**与共用小工具(P3-3b 拆包)。
//
// 为什么是接口:抽取器只用到五样东西 —— 预算、资产登记(两种)、外部转换器、链接解析。
// 收成接口后这一包不认识 Service 的锁/缓存/生命周期,也能被单独测试。
package extract

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nekoleamo/go-agent-harness/plugins/host/host-docview/budget"
	"github.com/nekoleamo/go-agent-harness/plugins/host/host-docview/render"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// Host 抽取器视角下的宿主能力。
type Host interface {
	// Budget 当前预算(源大小/预览/表格/资产/超时)。
	Budget() budget.Budget
	// RegisterAsset 登记 zip 内嵌资产(docx/pptx 的 media),返回不透明 ID。
	RegisterAsset(abs, part, mime string) string
	// RegisterFileAsset 登记同目录文件资产(markdown 图片等),返回不透明 ID。
	RegisterFileAsset(doc, abs, mime string) string
	// Conv 外部转换器(旧 Office → PDF);未启用时 Usable()=false。
	Conv() *render.Converter
	// ResolvePath 把文档内相对链接解析成可读路径(markdown 图片/附件)。
	ResolvePath(target string, strict bool) (string, error)
}

// Budget 预算别名(抽取器签名里出现得多)。
type Budget = budget.Budget

// timeUnix UnixNano → time.Time(视图元信息)。
func timeUnix(ns int64) time.Time { return time.Unix(0, ns) }

// maxInt 两数取大(表格跨度/列宽)。
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// containsMarker 列表里是否有以某前缀开头的项。
func containsMarker(list []string, prefix string) bool {
	for _, s := range list {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// realPathOrClean 资产登记用的路径归一(symlink 失败就退回去清)。
func realPathOrClean(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return filepath.Clean(p)
}

// Func 一个格式抽取器。abs 已过 resolver 与源大小预算;fi 为已 stat 的元信息。
type Func func(ctx context.Context, s Host, abs string, fi os.FileInfo, req sdk.DocRequest, format sdk.DocFormat) (*sdk.DocView, error)
