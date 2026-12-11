// sheets.go:表格读写的**域契约**(P3-3d/3e,ctx.sheets)。
//
// 为什么要有这一层,而不是让工具直接 import 内部实现：
//   - 能力归属：读/写 xlsx 是**通用表格能力**(对账、报表、库存、成绩单都要)，不是文档预览
//     插件的私产。工具面(sheet_read_range / sheet_write / sheet_formula)与 Starlark 的
//     sheet 函数都需要它；
//   - 红线：插件只 import sdk/。把表格能力放进 sdk 契约后，tool-doc 与 tool-workflow 都只依赖
//     sdk(与 ctx.doc / ctx.jobs 同款)，不要为了一个工具再给 internal/* 开例外。
//
// 语义边界(刻意小,扩之前先想清楚)：
//   - **读**按范围取单元格的**文本口径**(与预览里看到的一致:数字按十进制保真、日期按格式渲染)；
//   - **写**只写**新文件**(或显式 overwrite)。**不提供"改写已有工作簿"** —— 我们的写出子集
//     只有字符串/数值/公式/数字格式/列宽行高/合并/冻结/筛选,拿它去覆盖一份带图表、条件格式、
//     数据验证的真实报表,结果就是"看起来写成功了、打开发现少了一半东西"。要改真实报表,
//     应该由用户用 Excel 改,或者我们先把那个子集补齐。
package sdk

import "context"

// SheetCell 一个单元格(与 OOXML 的能力子集一一对应)。
//
// 取值优先级:Formula > Number > Text(空单元格是全零值)。这与写出侧一致 ——
// 一个单元格只能有一种"值形态",同时给两个就是调用方的 bug。
type SheetCell struct {
	// Text 文本值(写出为字符串单元格)。
	Text string
	// Number 数值的**十进制字符串**(写出原样进 <v>,不经 float64 —— 19 位订单号/长小数不丢精度)。
	Number string
	// Formula 公式(不含前导 "=")。给了它就不写 Text/Number。
	Formula string
	// Cached 公式的缓存值(十进制字符串)。空 = 不写 <v>,由 Excel 打开时重算。
	Cached string
	// Format 数字格式码("0.00" / "#,##0" / "yyyy-mm-dd" / "0.00%");空 = General。
	Format string
	// ColSpan/RowSpan 合并跨度(<=1 = 不合并)。起点格给跨度,被覆盖的格子留空。
	ColSpan, RowSpan int
}

// SheetData 一张工作表。
type SheetData struct {
	Name string
	Rows [][]SheetCell
	// ColWidths 列宽(1-based 列号 → 字符宽);RowHeights 行高(1-based 行号 → 磅)。
	ColWidths  map[int]float64
	RowHeights map[int]float64
	// FreezeRow/FreezeCol 冻结的行数/列数(0 = 不冻结)。
	FreezeRow, FreezeCol int
	// AutoFilter 是否给已用区域加自动筛选。
	AutoFilter bool
}

// SheetBook 一个工作簿(至少一张表)。
type SheetBook struct{ Sheets []SheetData }

// SheetRangeRequest 读范围请求。
type SheetRangeRequest struct {
	// Path 文件路径(存在的 .xlsx/.xlsm;不支持 .xls,那是另一套二进制格式)。
	Path string
	// Sheet 工作表名(空 = 第一张)。
	Sheet string
	// Row/Col 起点(0-based)。
	Row, Col int
	// Rows/Cols 取多少行/列(0 = 到底,但仍受插件预算约束)。
	Rows, Cols int
}

// SheetRange 读范围结果。
type SheetRange struct {
	Sheet string
	Row   int // 实际起点(0-based)
	Col   int
	// Cells 单元格**文本口径**(与预览一致:数值按十进制保真、日期/百分比按格式渲染)。
	Cells [][]string
	// TotalRows/TotalCols 该表的总行列数(用于"还差多少")。
	TotalRows, TotalCols int
	// Truncated 是否因预算/范围被截断(截断必须显式告知,不静默少给)。
	Truncated bool
	// Warnings 解析期的结构化告警(公式无缓存值、坏关系表等)。
	Warnings []string
}

// SheetsService 表格读写服务(ctx.sheets)。
//
// 提供方:host-docview(它已经有 OOXML 容器读写与预览管道)。消费方:sheet_* 工具与
// tool-workflow 的 Starlark 表格函数。
type SheetsService interface {
	// ReadRange 按范围读单元格(文本口径)。越界返回空 Cells(不是错误 —— 那是"已经到底")。
	ReadRange(ctx context.Context, req SheetRangeRequest) (*SheetRange, error)
	// Write 写出工作簿。overwrite=false 且文件已存在 → 显式报错(不静默覆盖别人的报表)。
	Write(ctx context.Context, path string, book SheetBook, overwrite bool) error
}
