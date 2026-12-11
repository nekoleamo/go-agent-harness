// Package host-docview(D 组文档预览线,host 插件):把任意格式归一化为 sdk.DocView,
// 供 TUI / Web(+桌面壳)/ headless(CLI + 模型工具)多端渲染同一个模型。
//
// 分层(见 docs/DOC_PREVIEW_PLAN.md §4.1):
//
//	resolver(沙箱/逃逸/deny-list)+ 预算 + 缓存 + 格式探测 + 各格式抽取器
//
// 纪律:插件只 import sdk 与标准库;默认纯内存(零写盘);缺失抽取器显式提示,不静默降级。
package hostdocview

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	pdf "github.com/Detective-XH/gopdf"

	"github.com/nekoleamo/go-agent-harness/plugins/host/host-docview/pdfium"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// Plugin 实现 host-docview(提供 ctx.doc;ctx.sandbox 可选注入)。
type Plugin struct{}

func (p *Plugin) Name() string { return "host-docview" }

// Start 提供 ctx.doc 服务(预算可由 manifest data 覆盖)+ 注册 /preview 命令。
func (p *Plugin) Start(c sdk.Ctx, m *sdk.Manifest) (sdk.Disposer, error) {
	var sb sdk.Sandbox
	_ = c.Inject("ctx.sandbox", &sb) // 可选:未装配则不限制读(TUI/CLI 单机场景)
	svc := New(Options{Sandbox: sb, Home: os.Getenv("GAH_HOME"), Logger: c.Logger()})
	if m != nil {
		svc.applyData(m.Data)
	}
	if err := c.Provide("ctx.doc", svc); err != nil {
		return nil, err
	}
	// ctx.sheets(P3-3d):表格读写契约(sdk.SheetsService)。与 ctx.doc 同一实现主体 ——
	// 读走预览管道(文本口径一致),写走 OOXML 写出子集。
	if err := c.Provide("ctx.sheets", &Sheets{s: svc}); err != nil {
		return nil, err
	}
	// /preview <路径>:发出 doc/open 意图事件,各端 UI(TUI/Web)订阅后本地打开预览
	// (命令不解锁任何读写能力,仅表达意图;真实访问仍经各端自己的 resolver 策略)。
	var cmds sdk.CommandRegistry
	if err := c.Inject("ctx.commands", &cmds); err != nil {
		return func() {}, nil // 命令表未装配(极简 headless):服务可用,命令缺省
	}
	dis, err := cmds.Register(sdk.CommandSpec{
		Name:  "preview",
		Usage: "/preview <文件路径>",
		Desc:  "在文档预览工作台打开文件(TUI pager / Web 面板;含 markdown/Office/PDF)",
		Run: func(args []string) (string, error) {
			p := strings.TrimSpace(strings.Join(args, " "))
			if p == "" {
				return "", fmt.Errorf("/preview <文件路径>")
			}
			// 先本地校验(格式可识别 + 路径可解析),避免把无效意图广播给各端
			if f, ok := FormatByName(p); !ok || f == sdk.DocFormatUnsupported {
				return "", fmt.Errorf("不支持预览的文件类型: %s", filepath.Base(p))
			}
			// 非 strict:本步只校验"可识别格式 + 路径可达"(TUI/CLI 语境);
			// 各端真正打开时再按自身策略(Web 经 /api/doc/* 的 strict 解析器)收窄根集合。
			if _, err := svc.Detect(context.Background(), sdk.DocRequest{Path: p}); err != nil {
				return "", err
			}
			if _, err := c.Emit(context.Background(), sdk.EventDocOpen, sdk.DocOpenEvent{Path: p}, sdk.Emit); err != nil {
				return "", err
			}
			return "已请求预览 " + p + "(TUI 弹 pager / Web 打开文档面板)", nil
		},
	})
	if err != nil {
		return func() {}, nil // 同名冲突(外部已注册):不覆盖,静默跳过(非致命)
	}
	return func() { dis() }, nil
}

// Options 构造选项。
type Options struct {
	Sandbox sdk.Sandbox
	Home    string // GAH_HOME(附件目录、config 拒绝判定与转换缓存根)
	Budget  Budget
	Logger  *slog.Logger
	// ExternalConverters 启用外部转换器(D6-2:soffice → PDF 高保真预览;默认关闭)。
	ExternalConverters bool
	// ExternalRaster 启用外部光栅(D6-1a/RST-1:pdftoppm → PNG;默认关闭)。
	ExternalRaster bool
	// SelfContainedRaster 启用自包含光栅(SELF-1 路线 B:pdfium.wasm + wazero 兜底;默认关闭)。
	// pdftoppm 可用时优先走外部路径(结果与 poppler 交叉核对更可靠)。
	SelfContainedRaster bool
	// PDFiumWASMPath 本地 pdfium.wasm 路径(空 = 用 $GAH_HOME/cache/pdfium 缓存或按 URL 取件)。
	PDFiumWASMPath string
	// PDFiumWASMURL 取件地址(空 = pdfium.DefaultWASMURL;仅在缓存未命中时使用)。
	PDFiumWASMURL string
	// Converter 注入的转换器(单测用;零值 = 按 ExternalConverters + Home 探测)。
	Converter *converter
}

// extractor 一个格式抽取器。abs 已过 resolver 与源大小预算;fi 为已 stat 的元信息。
type extractor func(ctx context.Context, s *Service, abs string, fi os.FileInfo, req sdk.DocRequest, format sdk.DocFormat) (*sdk.DocView, error)

// assetRef 资产位置:zip part(docx/pptx 的 media)或同目录文件(markdown 图片)。
// doc 为归属文档的 realpath(取回时校验,防跨文档串用资产 ID)。
type assetRef struct {
	kind string // zip | file
	doc  string
	abs  string
	part string
	mime string
}

// Service 实现 sdk.DocService。
type Service struct {
	sb     sdk.Sandbox
	res    *Resolver
	budget Budget
	cache  *docCache
	log    *slog.Logger

	extractors map[sdk.DocFormat]extractor
	pending    map[sdk.DocFormat]string // 未交付格式 → 计划切片(显式提示用)
	conv       converter                // D6-2 外部转换器(默认关闭)
	self       *selfRaster              // SELF-1 自包含光栅(默认关闭)

	assets map[string]assetRef
	// assetsMu 保护 assets 与 previewDocs:Preview/Asset 由 web 每请求一 goroutine
	// 并发调用,无锁读写 map 触发 fatal error: concurrent map writes(运行时 throw)。
	assetsMu sync.RWMutex
	// previewDocs 最近预览过的文档(前 = 最新,去重):资产表按此窗口淘汰(⑦)。
	// 元素的键与资产归属键一致(RegisterFileAsset 的 doc / RegisterAsset 的 abs)。
	previewDocs []string
}

// 资产表淘汰上限(⑦):资产是**元数据**(不含字节,读取时才按需打开文件),
// 故窗口给得宽松——目标是"大量不同文档常驻到进程退出"的老问题,而非字节内存。
const (
	maxAssetDocs    = 8    // 保留最近预览的文档数(窗口外文档的资产整体淘汰)
	maxAssetEntries = 2048 // 硬上限:超出则继续从最旧文档起淘汰(永不动最新一篇)
)

// New 构造文档服务(注册基线抽取器:text/code/binary/image/unsupported)。
func New(o Options) *Service {
	if o.Logger == nil {
		o.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	}
	s := &Service{
		sb:     o.Sandbox,
		res:    NewResolver(o.Sandbox, o.Home),
		budget: o.Budget.WithDefaults(),
		cache:  newDocCache(32, 64<<20),
		log:    o.Logger,
		assets: map[string]assetRef{},
	}
	s.extractors = map[sdk.DocFormat]extractor{
		sdk.DocFormatMarkdown:    extractMarkdown,
		sdk.DocFormatCSV:         extractTabular,
		sdk.DocFormatNotebook:    extractNotebook,
		sdk.DocFormatText:        extractTextOrCode,
		sdk.DocFormatCode:        extractTextOrCode,
		sdk.DocFormatBinary:      extractBinary,
		sdk.DocFormatImage:       extractImage,
		sdk.DocFormatPDF:         extractPDF,
		sdk.DocFormatDOCX:        extractDOCX,
		sdk.DocFormatXLSX:        extractXLSX,
		sdk.DocFormatPPTX:        extractPPTX,
		sdk.DocFormatHTML:        extractHTML,
		sdk.DocFormatUnsupported: extractUnsupported,
	}
	// 全部格式已有抽取器(D6-4 收口后 pending 为空);留空表以承载未来切片。
	s.pending = map[sdk.DocFormat]string{}
	// D6-2 外部转换器:显式注入优先(单测),否则按配置探测 PATH(探测不影响是否启用)。
	if o.Converter != nil {
		s.conv = *o.Converter
	} else {
		s.conv = newConverter(o.ExternalConverters, o.Home)
	}
	if o.ExternalRaster {
		s.conv.rasterOn = true
	}
	// SELF-1:自包含光栅后端(懒加载 wasm/运行时;缓存目录与 RST-1 同一根)
	path := o.PDFiumWASMPath
	if path == "" {
		path = os.Getenv("GAH_PDFIUM_WASM")
	}
	url := o.PDFiumWASMURL
	if url == "" {
		url = os.Getenv("GAH_PDFIUM_WASM_URL")
	}
	s.self = &selfRaster{enabled: o.SelfContainedRaster || envBool("GAH_SELF_CONTAINED_RASTER"),
		src:   pdfium.Source{Path: path, URL: url, Home: o.Home},
		cache: filepath.Join(s.conv.cacheDir, "raster")}
	return s
}

// applyData 让 manifest data 覆盖预算(部分覆盖,其余取默认)。
func (s *Service) applyData(data map[string]any) {
	if data == nil {
		return
	}
	num := func(key string) (int64, bool) {
		if v, ok := data[key]; ok {
			switch n := v.(type) {
			case int:
				return int64(n), true
			case int64:
				return n, true
			case float64:
				return int64(n), true
			}
		}
		return 0, false
	}
	if n, ok := num("max_input_mb"); ok && n > 0 {
		s.budget.MaxInputBytes = n << 20
	}
	if n, ok := num("max_preview_kb"); ok && n > 0 {
		s.budget.MaxPreviewBytes = n << 10
	}
	if n, ok := num("max_blocks"); ok && n > 0 {
		s.budget.MaxBlocks = int(n)
	}
	if n, ok := num("max_text_lines"); ok && n > 0 {
		s.budget.MaxTextLines = int(n)
	}
	if n, ok := num("timeout_seconds"); ok && n > 0 {
		s.budget.Timeout = time.Duration(n) * time.Second
	}
	s.budget = s.budget.WithDefaults()
	// D6-2:外部转换器开关(默认关闭;仅在显式 data.external_converters=true 时启用)
	if v, ok := data["external_converters"]; ok {
		switch b := v.(type) {
		case bool:
			s.conv.enabled = b
		case string:
			s.conv.enabled = strings.EqualFold(strings.TrimSpace(b), "true")
		}
	}
	// D6-1a/RST-1:外部光栅开关(默认关闭;data.external_raster=true 且本机有 pdftoppm 才可用)
	if v, ok := data["external_raster"]; ok {
		s.conv.rasterOn = truthy(v)
	}
	// SELF-1:自包含光栅开关与取件配置(默认关闭;pdftoppm 可用时优先)
	if s.self != nil {
		if v, ok := data["selfcontained_raster"]; ok {
			s.self.enabled = truthy(v)
		}
		if v, ok := data["pdfium_wasm_path"].(string); ok && strings.TrimSpace(v) != "" {
			s.self.src.Path = strings.TrimSpace(v)
		}
		if v, ok := data["pdfium_wasm_url"].(string); ok && strings.TrimSpace(v) != "" {
			s.self.src.URL = strings.TrimSpace(v)
		}
	}
}

// truthy 配置布尔宽容解析(bool / "true" / "1" / "yes")。
func truthy(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "true", "1", "yes", "on":
			return true
		}
	}
	return false
}

// envBool 环境变量布尔(仅显式真值;用于部署侧快捷开关)。
func envBool(key string) bool { return truthy(os.Getenv(key)) }

// Budget 返回生效预算(web 端点/工具展示与单测用)。
// guardPanic 把解析/渲染期的 panic 转成显式错误(2026-09-27 审计 C1-c)。
//
// 工具执行外层本来就有 recover(agentloop),但那只保证“工具不可用”且丢掉上下文;
// 文档解析面(10k+ 行 zip/xml/wasm,输入全是不可信字节)值得在这里就把崩溃收成可解释错误。
func guardPanic(op string, errp *error) {
	if p := recover(); p != nil {
		*errp = fmt.Errorf("文档%s内部错误(已拦截崩溃,请上报):%v", op, p)
	}
}

func (s *Service) Budget() Budget { return s.budget }

// Resolver 返回路径解析器(UI 层文件树复用同一策略)。
func (s *Service) Resolver() *Resolver { return s.res }

// RegisterExtractor 供后续切片(D1–D4)与外部测试注册抽取器。
func (s *Service) RegisterExtractor(f sdk.DocFormat, fn extractor) {
	s.extractors[f] = fn
	delete(s.pending, f)
}

// RegisterAsset 登记 zip 内嵌资产(docx/pptx 抽取器调用);返回不透明 ID。
// abs 会被 realpath 归—(与 resolver 产出的路径一致,避免 symlink 前缀差异)。
func (s *Service) RegisterAsset(abs, part, mime string) string {
	abs = realPathOrClean(abs)
	id := assetID(abs, part)
	s.assetsMu.Lock()
	s.assets[id] = assetRef{kind: assetKindZip, doc: abs, abs: abs, part: part, mime: mime}
	s.assetsMu.Unlock()
	return id
}

// RegisterFileAsset 登记同目录文件资产(markdown 图片等)并归属到文档 doc;返回不透明 ID。
func (s *Service) RegisterFileAsset(doc, abs, mime string) string {
	doc = realPathOrClean(doc)
	abs = realPathOrClean(abs)
	id := assetID(doc+"\x00"+abs, "")
	s.assetsMu.Lock()
	s.assets[id] = assetRef{kind: assetKindFile, doc: doc, abs: abs, mime: mime}
	s.assetsMu.Unlock()
	return id
}

func realPathOrClean(abs string) string {
	if rr, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(rr)
	}
	return filepath.Clean(abs)
}

// notePreview 标记文档为最近预览并淘汰窗口外的资产与缓存视图;返回被淘汰的文档(测试用)。
// 锁序:先 assetsMu 后 cache.mu(cache 侧无反向持锁路径)。
func (s *Service) notePreview(doc string) []string {
	s.assetsMu.Lock()
	s.previewDocs = promoteDoc(s.previewDocs, doc)
	var dropped []string
	for (len(s.previewDocs) > maxAssetDocs) ||
		(len(s.assets) > maxAssetEntries && len(s.previewDocs) > 1) {
		last := s.previewDocs[len(s.previewDocs)-1]
		s.previewDocs = s.previewDocs[:len(s.previewDocs)-1]
		dropped = append(dropped, last)
		deleteDocAssetsLocked(s.assets, last)
	}
	s.assetsMu.Unlock()
	for _, d := range dropped {
		s.cache.invalidatePath(d) // 缓存视图与资产同生共死(防取回已淘汰的资产 ID)
	}
	return dropped
}

// promoteDoc 把 doc 移到窗口最前(已存在则去重上浮)。
func promoteDoc(list []string, doc string) []string {
	out := make([]string, 0, len(list)+1)
	out = append(out, doc)
	for _, d := range list {
		if d != doc {
			out = append(out, d)
		}
	}
	return out
}

// deleteDocAssetsLocked 删除某文档的全部资产(调用方持 assetsMu)。
func deleteDocAssetsLocked(assets map[string]assetRef, doc string) {
	for id, ref := range assets {
		if ref.doc == doc {
			delete(assets, id)
		}
	}
}

// Detect 格式判定(经 resolver,仅扩展名 + %PDF- 魔数特例 + UTF-8 兜底)。
func (s *Service) Detect(ctx context.Context, req sdk.DocRequest) (sdk.DocFormat, error) {
	abs, _, err := s.prepare(req, false)
	if err != nil {
		return "", err
	}
	return s.detect(abs, req), nil
}

// Preview 富预览(带缓存)。
func (s *Service) Preview(ctx context.Context, req sdk.DocRequest) (view *sdk.DocView, err error) {
	defer guardPanic("预览", &err) // C1-c:第三方文档解析面(10k+ 行 zip/xml/wasm)不允许 panic 逃逸
	ctx, cancel := context.WithTimeout(ctx, s.budget.Timeout)
	defer cancel()

	abs, fi, err := s.prepare(req, true)
	if err != nil {
		return nil, err
	}
	format := s.detect(abs, req)
	// 资产窗口(⑦):本次预览的文档上浮到最新;顺带淘汰窗口外文档的资产与缓存视图。
	s.notePreview(abs)
	key := cacheKey{path: abs, size: fi.Size(), mtime: fi.ModTime().UnixNano(), params: paramSig(req)}
	if v, ok := s.cache.get(key); ok {
		return v, nil
	}
	var v *sdk.DocView
	if ex, ok := s.extractors[format]; ok {
		v, err = ex(ctx, s, abs, fi, req, format)
		if err != nil {
			return nil, err
		}
	} else {
		v = s.pendingView(req, abs, fi, format)
	}
	s.cache.put(key, v)
	return v, nil
}

// Text 行号化 Markdown(模型工具/CLI)。
func (s *Service) Text(ctx context.Context, req sdk.DocRequest) (*sdk.DocText, error) {
	v, err := s.Preview(ctx, req)
	if err != nil {
		return nil, err
	}
	return renderDocText(v, req, s.budget), nil
}

// Asset 取回内嵌资产(D0 无抽取器产出;D2/D3 起生效)。
func (s *Service) Asset(ctx context.Context, req sdk.DocRequest, assetID string) (io.ReadCloser, string, error) {
	abs, _, err := s.prepare(req, false)
	if err != nil {
		return nil, "", err
	}
	s.assetsMu.RLock()
	ref, ok := s.assets[assetID]
	s.assetsMu.RUnlock()
	if !ok || ref.doc != abs {
		return nil, "", fmt.Errorf("%w: 未知内嵌资产 %s", sdk.ErrDocUnsupported, assetID)
	}
	rc, mimeType, err := s.openAsset(ctx, ref)
	return rc, mimeType, err
}

// Raster 光栅化 PDF 页(D6-1a/RST-1;实现 sdk.DocRasterService)。
// 未启用/无 pdftoppm → ErrDocUnsupported;页越界 → ErrDocNotFound;产物超限 → ErrDocTooLarge。
// 外部后端缺失而走内置兜底时,兜底失败的错误会点明「缺 poppler」与替代做法(见下)。
func (s *Service) Raster(ctx context.Context, req sdk.DocRequest, page, dpi int) (rast *sdk.DocRaster, err error) {
	defer guardPanic("光栅化", &err) // C1-c:同 Preview(解析 + wasm/pdfium 两面)
	ctx, cancel := context.WithTimeout(ctx, s.budget.Timeout)
	defer cancel()
	abs, fi, err := s.prepare(req, true)
	if err != nil {
		return nil, err
	}
	if format := s.detect(abs, req); format != sdk.DocFormatPDF {
		return nil, fmt.Errorf("%w: 仅支持 PDF 光栅(当前 %s);旧 Office 可先用 external_converters 转 PDF",
			sdk.ErrDocUnsupported, format)
	}
	if !s.conv.rasterUsable() && !s.self.usable() {
		return nil, fmt.Errorf("%w: 光栅未启用(需 data.external_raster=true 且本机安装 poppler pdftoppm,或 data.selfcontained_raster=true 使用内置 pdfium.wasm)",
			sdk.ErrDocUnsupported)
	}
	if page <= 0 {
		page = 1
	}
	// 页数校验(越界显式报错,不做静默回退)
	if r, closer, err := openPDFFile(abs, fi.Size()); err == nil {
		total := r.NumPage()
		closer() // 读完立即释放句柄(否则 Windows 上源文件在测试清理时被占用)
		if total > 0 && page > total {
			return nil, fmt.Errorf("%w: 页码越界(共 %d 页)", sdk.ErrDocNotFound, total)
		}
	}
	d := clampDPI(dpi)
	var pngPath, warn string
	if s.conv.rasterUsable() {
		pngPath, err = s.conv.rasterPDF(ctx, abs, fi.Size(), fi.ModTime().UnixNano(), page, d)
	} else {
		pngPath, warn, err = s.self.renderPDF(ctx, abs, fi.Size(), fi.ModTime().UnixNano(), page, d)
		if err != nil && !strings.Contains(err.Error(), "过大") {
			// 外部后端不可用时如实说清「为何不可用 + 内置兜底为何失败」:只报 pdfium
			// 取件/渲染的原始错误(如 context deadline exceeded)会被误读成纯网络问题。
			// 理由是两条,不能一句「缺 poppler」盖全:开关关掉时 poppler 可能就在机器上。
			reason := "外部光栅未启用(data.external_raster=false)"
			if s.conv.rasterOn {
				reason = "本机未检测到 poppler pdftoppm(外部光栅不可用)"
			}
			err = fmt.Errorf("%s,内置 pdfium.wasm 兜底也失败: %v(可安装 poppler pdftoppm 并启用 data.external_raster,或用 data.pdfium_wasm_path 指定本地 wasm 离线部署)", reason, err)
		}
		if warn != "" {
			s.log.Warn("自包含光栅告警", "file", filepath.Base(abs), "page", page, "warn", warn)
		}
	}
	if err != nil {
		if strings.Contains(err.Error(), "过大") {
			return nil, fmt.Errorf("%w: %v", sdk.ErrDocTooLarge, err)
		}
		return nil, fmt.Errorf("%w: %v", sdk.ErrDocParse, err)
	}
	data, err := os.ReadFile(pngPath)
	if err != nil {
		return nil, fmt.Errorf("%w: 光栅产物不可读: %v", sdk.ErrDocParse, err)
	}
	w, h := pngDims(data)
	return &sdk.DocRaster{
		Path: displayPath(req, abs), Page: page, DPI: d, W: w, H: h,
		Bytes: int64(len(data)), Mime: "image/png", Data: data, CachePath: pngPath,
	}, nil
}

// openPDFFile 打开 PDF 读取器(仅用于页数校验;失败不致命,由后续步骤报错)。
// openPDFFile 打开并解析 PDF。调用方用完 Reader 后必须调 closer:
// gopdf 的 Reader 持有 io.ReaderAt 做惰性读,文件要活到读结束;但一旦读完就丢
// 就会漏句柄 —— Windows 上表现为删不掉源文件(Access is denied),POSIX 无症状。
func openPDFFile(abs string, size int64) (*pdf.Reader, func(), error) {
	f, err := os.Open(abs)
	if err != nil {
		return nil, nil, err
	}
	r, err := openPDF(f, size)
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return r, func() { f.Close() }, nil
}

// pngDims 读 PNG 宽高(失败返回 0,0;不影响光栅成功)。
func pngDims(data []byte) (int, int) {
	img, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0
	}
	return img.Width, img.Height
}

// Raw 原生字节(Range/下载用;调用方负责 Close)。
func (s *Service) Raw(ctx context.Context, req sdk.DocRequest) (io.ReadSeekCloser, string, error) {
	abs, _, err := s.prepare(req, true)
	if err != nil {
		return nil, "", err
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", sdk.ErrDocNotFound, err)
	}
	head := make([]byte, 16)
	n, _ := f.Read(head)
	_, _ = f.Seek(0, 0)
	return f, mimeOf(abs, head[:n]), nil
}

// prepare 解析路径 + stat + 源大小预算。
func (s *Service) prepare(req sdk.DocRequest, checkSize bool) (string, os.FileInfo, error) {
	abs, err := s.res.Resolve(req.Path, req.Strict)
	if err != nil {
		return "", nil, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %v", sdk.ErrDocNotFound, err)
	}
	limit := s.budget.MaxInputBytes
	if req.MaxInputBytes > 0 {
		limit = req.MaxInputBytes
	}
	if checkSize && fi.Size() > limit {
		return "", nil, fmt.Errorf("%w: %s 大小 %d 字节超出上限 %d", sdk.ErrDocTooLarge, fi.Name(), fi.Size(), limit)
	}
	return abs, fi, nil
}

// detect 扩展名优先;未知/缺失才读头部兜底。
func (s *Service) detect(abs string, req sdk.DocRequest) sdk.DocFormat {
	if f, ok := formatByExt(abs); ok {
		return f
	}
	if req.NoAssets {
		return sdk.DocFormatBinary
	}
	f, err := os.Open(abs)
	if err != nil {
		return sdk.DocFormatBinary
	}
	defer f.Close()
	return sniffFormat(f)
}

// pendingView 未交付格式的显式提示视图(仍然可下载/raw;绝不假装完整)。
func (s *Service) pendingView(req sdk.DocRequest, abs string, fi os.FileInfo, format sdk.DocFormat) *sdk.DocView {
	v := baseView(req, abs, fi.Size(), fi.ModTime().UnixNano(), format)
	slice := s.pending[format]
	if slice == "" {
		slice = "后续切片"
	}
	v.Warnings = append(v.Warnings, fmt.Sprintf("格式 %s 的解析抽取器尚未交付(%s);当前仅返回文件信息", format, slice))
	v.Blocks = []sdk.DocBlock{{
		Kind: sdk.DocBlockNote,
		Text: fmt.Sprintf("%s(%s,%d 字节)的在线预览依赖 %s", v.Name, format, fi.Size(), slice),
	}}
	return v
}

func timeUnix(ns int64) time.Time { return time.Unix(0, ns) }

// FormatByName 纯名字判定(不触碰文件系统;供 doc_list/UI 行尾按钮等做候选标注)。
func FormatByName(name string) (sdk.DocFormat, bool) { return formatByExt(name) }

// PreviewableExts 可预览扩展名(升序,UI 白名单与文档用)。
func PreviewableExts() []string {
	out := make([]string, 0, len(extFormats))
	for e := range extFormats {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}

// BaseName 便捷:取展示名(去掉目录,空则原样)。
func BaseName(p string) string { return filepath.Base(strings.TrimSpace(p)) }
