// Package ooxml:OOXML(Office Open XML)容器的**通用读写层**(P3-3b 从 host-docview 下沉)。
//
// 为什么单独成包:zip 容器 + 内容类型 + 关系图 + 部件预算是 **Office 格式的公共地基**,
// 与"文档预览这个产品功能"无关。它此前长在 plugins/host/host-docview 里 —— 那个包既做
// 读(逐格式抽取)、又做渲染、又做预算,写表(sheet_write)再来一处就只能复制粘贴。
//
// 纪律(对齐 DOC_PREVIEW_PLAN §5.3,照搬不放松):
//   - 只用标准库(archive/zip + encoding/xml),零第三方依赖、无 CGO;
//   - 大部件不整体 Unmarshal:流式解析由调用方做,这里只给 Reader;
//   - 每次部件读取都过 zip 预算(单 part / 累计 / 膨胀比三重封顶),**不信声明尺寸**;
//   - 关系图惰性解析并缓存。
package ooxml

import (
	"archive/zip"
	"encoding/xml"
	"fmt"
	"image"
	_ "image/gif"  // 注册 GIF 解码器(容器内图片尺寸探测)
	_ "image/jpeg" // 注册 JPEG 解码器
	_ "image/png"  // 注册 PNG 解码器
	"io"
	"path"
	"strings"
)

// Limit 容器读取预算(由调用方按自己的 Budget 映射而来;这里不依赖任何上层类型)。
type Limit struct {
	// MaxPart 单个部件解压后上限(字节)。
	MaxPart int64
	// MaxTotal 容器内累计解压上限(字节)。
	MaxTotal int64
	// MaxRatio 单部件膨胀比上限(解压/压缩,> 1 MiB 的部件才查)。
	MaxRatio int64
}

// Rel 一条 OPC 关系(Id → 类型 + 目标)。
type Rel struct {
	ID     string
	Type   string
	Target string // 已归一为容器内绝对路径(/word/media/image1.png 形态,无前导斜杠)
}

// Package OOXML 容器读取器。
type Package struct {
	abs       string
	zr        *zip.ReadCloser
	files     map[string]*zip.File
	relsCache map[string]map[string]Rel
	lim       Limit
	total     int64 // 已登记(预扣)的解压后字节合计
	// Warnings 容器级解析警告(去重 + 上限 50 条;调用方汇总进自己的 DocView)。
	Warnings []string
}

// Open 打开 OOXML 容器(校验 zip 爆炸预算)。
func Open(abs string, lim Limit) (*Package, error) {
	zr, err := zip.OpenReader(abs)
	if err != nil {
		return nil, fmt.Errorf("打开 OOXML 容器失败: %w", err)
	}
	p := &Package{abs: abs, zr: zr, files: map[string]*zip.File{}, relsCache: map[string]map[string]Rel{}, lim: lim}
	for _, f := range zr.File {
		p.files[strings.TrimPrefix(f.Name, "/")] = f
	}
	// 容器级预检:总解压量声明超限直接拒绝(防"很多大部件"绕过单 part 检查)。
	if err := p.precheck(); err != nil {
		_ = zr.Close()
		return nil, err
	}
	return p, nil
}

// Path 容器文件路径(诊断用)。
func (p *Package) Path() string { return p.abs }

// precheck 全容器声明尺寸预检(单 part / 单 part 膨胀比;累计由 read 路径按需扣减)。
func (p *Package) precheck() error {
	for name, f := range p.files {
		if f.FileInfo().IsDir() {
			continue
		}
		if err := p.check(name, int64(f.UncompressedSize64), int64(f.CompressedSize64)); err != nil {
			return err
		}
	}
	return nil
}

// check 解压前校验单 part 声明尺寸与压缩比,并按声明尺寸预扣累计额度
// (声明值不可信:实际读取仍经 io.LimitReader(声明+1) 封顶)。
func (p *Package) check(name string, uncompressed, compressed int64) error {
	if uncompressed > p.lim.MaxPart {
		return &TooLargeError{Part: name, Size: uncompressed, Limit: p.lim.MaxPart, Kind: "单 part 上限"}
	}
	if compressed > 0 && uncompressed > 1<<20 {
		if ratio := uncompressed / compressed; ratio > p.lim.MaxRatio {
			return &TooLargeError{Part: name, Size: ratio, Limit: p.lim.MaxRatio, Kind: "膨胀比(疑似解压炸弹)"}
		}
	}
	if p.total+uncompressed > p.lim.MaxTotal {
		return &TooLargeError{Size: p.total + uncompressed, Limit: p.lim.MaxTotal, Kind: "容器累计上限(疑似解压炸弹)"}
	}
	p.total += uncompressed
	return nil
}

// TooLargeError 容器超预算(结构化错误:调用方据此给用户可操作提示)。
type TooLargeError struct {
	Part  string
	Size  int64
	Limit int64
	Kind  string
}

func (e *TooLargeError) Error() string {
	if e.Part != "" {
		return fmt.Sprintf("zip 条目 %s 超%s:%d > %d", e.Part, e.Kind, e.Size, e.Limit)
	}
	return fmt.Sprintf("zip 解压超%s:%d > %d", e.Kind, e.Size, e.Limit)
}

// Close 关闭容器。
func (p *Package) Close() error { return p.zr.Close() }

// Has 部件是否存在。
func (p *Package) Has(name string) bool {
	_, ok := p.files[strings.TrimPrefix(name, "/")]
	return ok
}

// HasPrefix 是否存在某前缀的部件(如 word/header)。
func (p *Package) HasPrefix(prefix string) bool {
	for n := range p.files {
		if strings.HasPrefix(n, prefix) {
			return true
		}
	}
	return false
}

// Part 取部件条目(存在性/声明尺寸查询用;读取内容请用 Reader,它会再封顶一次)。
func (p *Package) Part(name string) (*zip.File, bool) {
	f, ok := p.files[strings.TrimPrefix(name, "/")]
	return f, ok
}

// Parts 遍历全部部件名(渲染侧按前缀找图片等用)。
func (p *Package) Parts() map[string]*zip.File { return p.files }

// Reader 打开部件读取流(预算已由 precheck 校验;读取按真实字节数再封顶)。
func (p *Package) Reader(name string) (io.ReadCloser, error) {
	f, ok := p.files[strings.TrimPrefix(name, "/")]
	if !ok {
		return nil, fmt.Errorf("容器缺少部件 %s", name)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("读取部件 %s 失败: %w", name, err)
	}
	limit := int64(f.UncompressedSize64) + 1
	return io.NopCloser(io.LimitReader(rc, limit)), nil
}

// ReadAll 读一个部件的全部字节(经 Reader 的封顶;不存在/超限报错)。
//
// 给"写侧需要整份模板"与"小部件整体解析"用;大部件请继续用 Reader 流式解析。
func (p *Package) ReadAll(name string) ([]byte, error) {
	rc, err := p.Reader(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	return io.ReadAll(rc)
}

// ContentTypes 解析 [Content_Types].xml → 扩展名/部件 → 内容类型。
func (p *Package) ContentTypes() (byExt, byPart map[string]string) {
	byExt, byPart = map[string]string{}, map[string]string{}
	rc, err := p.Reader("[Content_Types].xml")
	if err != nil {
		return byExt, byPart
	}
	defer func() { _ = rc.Close() }()
	var ct struct {
		Defaults []struct {
			Extension   string `xml:"Extension,attr"`
			ContentType string `xml:"ContentType,attr"`
		} `xml:"Default"`
		Overrides []struct {
			PartName    string `xml:"PartName,attr"`
			ContentType string `xml:"ContentType,attr"`
		} `xml:"Override"`
	}
	if err := xml.NewDecoder(rc).Decode(&ct); err != nil {
		return byExt, byPart
	}
	for _, d := range ct.Defaults {
		byExt[strings.ToLower(d.Extension)] = d.ContentType
	}
	for _, ov := range ct.Overrides {
		byPart[strings.TrimPrefix(ov.PartName, "/")] = ov.ContentType
	}
	return byExt, byPart
}

// PartType 部件内容类型(Override 优先,其次按扩展名 Default)。
func (p *Package) PartType(name string) string {
	byExt, byPart := p.ContentTypes()
	name = strings.TrimPrefix(name, "/")
	if t, ok := byPart[name]; ok {
		return t
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	return byExt[ext]
}

// MainPart 依内容类型找主部件(docx: word/document.xml;xlsx: xl/workbook.xml;
// pptx: ppt/presentation.xml)。先查 _rels/.rels 的 officeDocument 关系,失败回退固定候选。
func (p *Package) MainPart(kind string) string {
	for _, rel := range p.Rels("") {
		if strings.HasSuffix(rel.Type, "/officeDocument") {
			return rel.Target
		}
	}
	switch kind {
	case "docx":
		return "word/document.xml"
	case "xlsx":
		return "xl/workbook.xml"
	case "pptx":
		return "ppt/presentation.xml"
	}
	return ""
}

// Rels 解析某部件的关系表(part 为空 = 包根 _rels/.rels)。
func (p *Package) Rels(part string) map[string]Rel {
	part = strings.TrimPrefix(part, "/")
	if cached, ok := p.relsCache[part]; ok {
		return cached
	}
	base := path.Dir(part)
	if base == "." {
		base = ""
	}
	relsName := path.Join(base, "_rels", path.Base(part)+".rels")
	if part == "" {
		relsName = "_rels/.rels"
	}
	out := map[string]Rel{}
	rc, err := p.Reader(relsName)
	if err != nil {
		p.relsCache[part] = out
		return out
	}
	defer func() { _ = rc.Close() }()
	var rl struct {
		Rels []struct {
			ID         string `xml:"Id,attr"`
			Type       string `xml:"Type,attr"`
			Target     string `xml:"Target,attr"`
			TargetMode string `xml:"TargetMode,attr"`
		} `xml:"Relationship"`
	}
	if err := xml.NewDecoder(rc).Decode(&rl); err != nil {
		p.AddWarning(fmt.Sprintf("关系表 %s 解析失败: %v", relsName, err))
		p.relsCache[part] = out
		return out
	}
	for _, r := range rl.Rels {
		target := r.Target
		if r.TargetMode == "External" || strings.Contains(target, "://") {
			out[r.ID] = Rel{ID: r.ID, Type: r.Type, Target: target}
			continue
		}
		if strings.HasPrefix(target, "/") {
			target = strings.TrimPrefix(target, "/")
		} else {
			target = path.Join(base, target)
		}
		out[r.ID] = Rel{ID: r.ID, Type: r.Type, Target: path.Clean(target)}
	}
	p.relsCache[part] = out
	return out
}

// ImageDims 读取容器内图片部件并探测尺寸(PNG/JPEG/GIF;失败不致命)。
func (p *Package) ImageDims(part string) (int, int, error) {
	rc, err := p.Reader(part)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = rc.Close() }()
	cfg, _, err := image.DecodeConfig(rc)
	if err != nil {
		return 0, 0, err
	}
	return cfg.Width, cfg.Height, nil
}

// AddWarning 汇总容器解析警告(去重 + 上限 50 条)。
func (p *Package) AddWarning(msg string) {
	for _, w := range p.Warnings {
		if w == msg {
			return
		}
	}
	if len(p.Warnings) >= 50 {
		return
	}
	p.Warnings = append(p.Warnings, msg)
}
