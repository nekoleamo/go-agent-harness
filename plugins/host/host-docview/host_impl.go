// host_impl.go:Service 对 extract.Host 的实现(P3-3b)。
//
// 抽取器只需要五样东西,这里把它们从 Service 上开出来。**不做缓存/加锁** ——
// 这些方法都只是一层转发,语义仍由 Service 的既有实现承担(预算在构造时已归一)。
package hostdocview

import (
	"github.com/nekoleamo/go-agent-harness/plugins/host/host-docview/budget"
	"github.com/nekoleamo/go-agent-harness/plugins/host/host-docview/render"
)

// Budget 当前预算(实现 extract.Host)。
func (s *Service) Budget() budget.Budget { return s.budget }

// Conv 外部转换器(实现 extract.Host)。
func (s *Service) Conv() *render.Converter { return &s.conv }

// ResolvePath 文档内相对链接解析(实现 extract.Host;strict 语义同 Resolver)。
func (s *Service) ResolvePath(target string, strict bool) (string, error) {
	return s.res.Resolve(target, strict)
}
