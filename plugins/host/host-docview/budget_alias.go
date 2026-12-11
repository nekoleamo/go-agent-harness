// budget_alias.go:预算类型在本包的**别名**(P3-3b 拆包)。
//
// 真正的实现在 plugins/host/host-docview/budget —— 那一包只认数字(上限/超时),不认识
// sdk.DocView、也不认识 Service,所以可以被抽取器、写侧、Starlark 表格 API 共用。
// 这里保留别名与旧函数名,是为了让 service.go 与 130 条既有用例一个字都不用改。
package hostdocview

import "github.com/nekoleamo/go-agent-harness/plugins/host/host-docview/budget"

// Budget 文档预览预算(实现见 budget.Budget)。
type Budget = budget.Budget

// DefaultBudget 默认预算(实现见 budget.Default)。
func DefaultBudget() Budget { return budget.Default() }
