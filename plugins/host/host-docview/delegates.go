// delegates.go:root 对 extract 包里几个共用小函数的转发(P3-3b)。
//
// 为什么留转发而不是让 root 直接调 extract.Xxx:list.go/service.go 里的调用点有一批,
// 逐个改既吵又容易漏;转发只有四行,且它们本来就是"同一件事的两种写法"。
package hostdocview

import (
	pdf "github.com/Detective-XH/gopdf"
	"github.com/nekoleamo/go-agent-harness/plugins/host/host-docview/extract"
	"github.com/nekoleamo/go-agent-harness/sdk"
	"io"
	"os"
)

func displayPath(req sdk.DocRequest, abs string) string { return extract.DisplayPath(req, abs) }

func formatByExt(name string) (sdk.DocFormat, bool) { return extract.FormatByExt(name) }

func sniffFormat(r io.Reader) sdk.DocFormat { return extract.SniffFormat(r) }

func openPDF(f *os.File, size int64) (*pdf.Reader, error) { return extract.OpenPDF(f, size) }

func baseView(req sdk.DocRequest, abs string, size int64, modTime int64, format sdk.DocFormat) *sdk.DocView {
	return extract.BaseView(req, abs, size, modTime, format)
}

func mimeOf(name string, head []byte) string { return extract.MimeOf(name, head) }
