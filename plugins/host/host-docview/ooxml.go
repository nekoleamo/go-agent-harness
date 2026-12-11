// ooxml.go:host-docview 侧的 OOXML 容器适配层(P3-3b)。
//
// 真正的实现已下沉到 internal/ooxml(那是 Office 格式的公共地基,与"文档预览"无关)。
// 这里只留一层**薄适配**:把 docview 的 Budget 映射成 ooxml.Limit、把容器错误翻译成
// sdk.ErrDocParse / ErrDocTooLarge,并保留原有的小写方法名 —— 十几处抽取器里的调用点
// 一个字都不用改(改名会在 8000 行里制造一堆无意义 diff,而它们并不是这次要动的东西)。
package hostdocview

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"

	ooxmlpkg "github.com/nekoleamo/go-agent-harness/internal/ooxml"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// ooxmlRel 保留旧名(仅有 2 处引用),语义等同 ooxmlpkg.Rel。
type ooxmlRel = ooxmlpkg.Rel

// ooxml 容器句柄(嵌入下沉包的类型,方法同名转发)。
type ooxml struct {
	*ooxmlpkg.Package
}

// openOOXML 打开容器;预算取 docview 的 Budget。
func openOOXML(abs string, b Budget) (*ooxml, error) {
	p, err := ooxmlpkg.Open(abs, ooxmlLimit(b))
	if err != nil {
		return nil, translateOOXMLErr(err)
	}
	return &ooxml{p}, nil
}

// ooxmlLimit Budget → 容器预算。
func ooxmlLimit(b Budget) ooxmlpkg.Limit {
	return ooxmlpkg.Limit{MaxPart: b.MaxZipPartBytes, MaxTotal: b.MaxZipTotal, MaxRatio: b.MaxZipRatio}
}

// translateOOXMLErr 容器错误 → sdk 的结构化错误(上层据此给"文件太大/损坏"的可操作提示)。
// 为什么在这层翻译:internal/ooxml 不认识 sdk 的错误分类(它要保持与上层解耦)。
func translateOOXMLErr(err error) error {
	var tl *ooxmlpkg.TooLargeError
	if errors.As(err, &tl) {
		return fmt.Errorf("%w: %s", sdk.ErrDocTooLarge, tl.Error())
	}
	return fmt.Errorf("%w: %s", sdk.ErrDocParse, err.Error())
}

// 兼容旧调用点的薄方法(实现全在 ooxmlpkg,这里只是小写别名)。
func (o *ooxml) has(name string) bool                      { return o.Has(name) }
func (o *ooxml) hasPrefix(prefix string) bool              { return o.HasPrefix(prefix) }
func (o *ooxml) reader(name string) (io.ReadCloser, error) { return o.Reader(name) }
func (o *ooxml) rels(part string) map[string]ooxmlRel      { return o.Rels(part) }
func (o *ooxml) partType(name string) string               { return o.PartType(name) }
func (o *ooxml) mainPart(kind string) string               { return o.MainPart(kind) }
func (o *ooxml) addWarning(msg string)                     { o.AddWarning(msg) }
func (o *ooxml) imageDims(part string) (int, int, error)   { return o.ImageDims(part) }
func (o *ooxml) parts() map[string]*zip.File               { return o.Parts() }
func (o *ooxml) abs() string                               { return o.Path() }
