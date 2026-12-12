// 本文件:shell 词法扫描与形态判定(引号/heredoc/展开/设备名/glob 头)。
package policyguard

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// ---------- 词法/形态工具 ----------

// hasShellExpansion 变量或命令替换:落点不可静态确定。
func hasShellExpansion(s string) bool {
	return strings.ContainsAny(s, "$`")
}

// isDevicePath 伪设备(/dev/null、/dev/stdout、/dev/fd/N 等):写它不构成文件系统变更。
func isDevicePath(p string) bool {
	if shellWinSemantics {
		// Windows 保留设备名(NUL 等等价 /dev/null):写它不产生文件系统变更。
		// 只在 Windows 语义下豁免:POSIX 上一个真名叫 `nul` 的文件不应被跳过裁决。
		switch strings.ToLower(strings.TrimSpace(p)) {
		case "nul", "con", "prn", "aux":
			return true
		}
	}
	if !strings.HasPrefix(p, "/dev/") {
		return false
	}
	rest := strings.TrimPrefix(p, "/dev/")
	if strings.HasPrefix(rest, "fd/") || strings.HasPrefix(rest, "stdin") ||
		strings.HasPrefix(rest, "stdout") || strings.HasPrefix(rest, "stderr") {
		return true
	}
	switch rest {
	case "null", "zero", "full", "random", "urandom", "tty", "console":
		return true
	}
	return false
}

// globHead 通配符前缀:返回首个含通配符的段之前的路径前缀;无通配符时 isGlob=false。
// 前缀是目标的祖先目录,对前缀做归属裁决是安全方向(不会放过越界写)。
func globHead(p string) (string, bool) {
	segs := strings.Split(p, "/")
	head := ""
	for i, seg := range segs {
		if strings.ContainsAny(seg, "*?[") {
			return head, true
		}
		if i == 0 {
			head = seg // 绝对路径首段为空、`./x` 为 `.`、`a/b` 为 `a`
			continue
		}
		head = strings.TrimSuffix(head, "/") + "/" + seg
	}
	return head, false
}

// expandTilde 展开 `~` 与 `~/...`;`~user` 无法可靠定位(isGlob 语义的 ok=false)。
// 家目录走 sdk.UserHome()(单一事实源):`~` 要按**用户 shell** 的口径展(MSYS 看 HOME,
// 不是 %USERPROFILE%),否则展出来的家与拒据目录/敏感文件判定不是同一个。
func expandTilde(p string) (string, bool) {
	if p != "~" && !strings.HasPrefix(p, "~/") {
		return "", false
	}
	home := sdk.UserHome()
	if home == "" {
		return "", false
	}
	if p == "~" {
		return home, true
	}
	return filepath.Join(home, strings.TrimPrefix(p, "~/")), true
}

// ---------- 词法扫描 ----------

type shellTokKind int

const (
	tokWord       shellTokKind = iota
	tokSep                     // ; && || & ( ) 换行:命令边界
	tokPipe                    // |
	tokWriteRedir              // > >> &> <> 及其 fd 前缀形态:下一词是写目标
	tokReadRedir               // <:下一词是读目标
	tokFdDup                   // 2>&1 / >&2 等:无路径目标
	tokHeredoc                 // << / <<-:下一词是定界符(非路径),正文整体跳过
)

type shellTok struct {
	kind shellTokKind
	text string
}

// scanShell 极简 shell 词法:引号/转义归一,识别运算符、重定向、heredoc 正文。
// 不做任何展开(变量/命令替换保留字面量),顺序与 shell 一致。
func scanShell(cmd string) []shellTok {
	var (
		toks     []shellTok
		heredocs []string
	)
	i, n := 0, len(cmd)
	for i < n {
		c := cmd[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '\n':
			i++
			toks = append(toks, shellTok{kind: tokSep, text: "\n"})
			// 换行后是 heredoc 正文:按定界符逐行跳过(正文里的 `>` 等不是命令)
			for len(heredocs) > 0 {
				delim := heredocs[0]
				heredocs = heredocs[1:]
				j, ok := skipHeredocBody(cmd, i, delim)
				if !ok {
					return toks // 未闭合:其余文本按正文处理,停止扫描(不误判为命令)
				}
				i = j
			}
		case c == '#':
			for i < n && cmd[i] != '\n' {
				i++
			}
		case c == '\\' && i+1 < n && cmd[i+1] == '\n':
			i += 2 // 行连接
		case isOpStart(c):
			tok, j := scanOp(cmd, i)
			if tok.kind == tokHeredoc {
				heredocs = append(heredocs, "") // 占位,定界符在下一个词
			}
			toks = append(toks, tok)
			i = j
		default:
			word, j := scanWord(cmd, i)
			if j == i { // 未预期的单字符:跳过,防死循环
				i++
				continue
			}
			if isAllDigits(word) && j < n && (cmd[j] == '>' || cmd[j] == '<') {
				i = j // fd 前缀(2>file):丢弃,重定向语义由运算符分支处理
				continue
			}
			if len(heredocs) > 0 {
				for k := range heredocs {
					if heredocs[k] == "" {
						heredocs[k] = unquoteRaw(word) // 记定界符(按队列顺序)
						break
					}
				}
			}
			toks = append(toks, shellTok{kind: tokWord, text: word})
			i = j
		}
	}
	return toks
}

// scanWord 扫描一个词(引号内容去掉引号,转义归一,变量/命令替换保留字面量);
// 遇到未加引号的运算符字符或空白即结束。
func scanWord(cmd string, i int) (string, int) {
	var b strings.Builder
	n := len(cmd)
	for i < n {
		c := cmd[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			return b.String(), i
		case c == '\'':
			j := i + 1
			for j < n && cmd[j] != '\'' {
				j++
			}
			b.WriteString(cmd[i+1 : min(j, n)])
			if j < n {
				j++
			}
			i = j
		case c == '"':
			j := i + 1
			for j < n {
				if cmd[j] == '\\' && j+1 < n {
					j += 2
					continue
				}
				if cmd[j] == '"' {
					break
				}
				j++
			}
			inner := cmd[i+1 : min(j, n)]
			b.WriteString(strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\$`, `$`).Replace(inner))
			if j < n {
				j++
			}
			i = j
		case c == '\\':
			if i+1 < n {
				if cmd[i+1] == '\n' {
					i += 2
					continue
				}
				b.WriteByte(cmd[i+1])
				i += 2
				continue
			}
			i++
		case c == '$' && i+1 < n && cmd[i+1] == '(':
			j := skipDollarParen(cmd, i)
			b.WriteString(cmd[i:j])
			i = j
		case c == '`':
			j := i + 1
			for j < n && cmd[j] != '`' {
				j++
			}
			if j < n {
				j++
			}
			b.WriteString(cmd[i:j])
			i = j
		case isOpStart(c):
			return b.String(), i
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), i
}

// unquoteRaw 去引号(heredoc 定界符判定用)。
func unquoteRaw(w string) string {
	return strings.NewReplacer(`"`, "", `'`, "").Replace(w)
}

func isOpStart(c byte) bool {
	switch c {
	case ';', '&', '|', '<', '>', '(', ')':
		return true
	}
	return false
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// scanOp 扫描运算符(fd 前缀已由调用方丢弃)。
func scanOp(cmd string, i int) (shellTok, int) {
	rest := cmd[i:]
	switch {
	case strings.HasPrefix(rest, "<<-"):
		return shellTok{kind: tokHeredoc, text: "<<"}, i + 3
	case strings.HasPrefix(rest, "<<"):
		return shellTok{kind: tokHeredoc, text: "<<"}, i + 2
	case strings.HasPrefix(rest, "&&"):
		return shellTok{kind: tokSep, text: "&&"}, i + 2
	case strings.HasPrefix(rest, "||"):
		return shellTok{kind: tokSep, text: "||"}, i + 2
	case strings.HasPrefix(rest, "&>>"):
		return shellTok{kind: tokWriteRedir, text: "&>>"}, i + 3
	case strings.HasPrefix(rest, "&>"):
		return shellTok{kind: tokWriteRedir, text: "&>"}, i + 2
	case strings.HasPrefix(rest, ">>"):
		return shellTok{kind: tokWriteRedir, text: ">>"}, i + 2
	case strings.HasPrefix(rest, "<>"):
		return shellTok{kind: tokWriteRedir, text: "<>"}, i + 2
	case strings.HasPrefix(rest, ">&"), strings.HasPrefix(rest, "&>&"):
		j := i + 2
		if strings.HasPrefix(rest, "&>&") {
			j = i + 3
		}
		for j < len(cmd) && (cmd[j] == '-' || (cmd[j] >= '0' && cmd[j] <= '9')) {
			j++
		}
		return shellTok{kind: tokFdDup, text: ">&"}, j
	case rest[0] == '>':
		return shellTok{kind: tokWriteRedir, text: ">"}, i + 1
	case rest[0] == '<':
		return shellTok{kind: tokReadRedir, text: "<"}, i + 1
	case rest[0] == '|':
		return shellTok{kind: tokPipe, text: "|"}, i + 1
	}
	return shellTok{kind: tokSep, text: string(rest[0])}, i + 1
}

// skipDollarParen 跳过 `$( ... )`(含嵌套与引号),返回结束位置(越过 `)`)。
func skipDollarParen(cmd string, i int) int {
	n, depth := len(cmd), 0
	for j := i; j < n; j++ {
		switch cmd[j] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return j + 1
			}
		case '\'', '"':
			q := cmd[j]
			for j+1 < n && cmd[j+1] != q {
				j++
			}
		}
	}
	return n
}

// skipHeredocBody 从 idx 起逐行跳过 heredoc 正文,直到仅含定界符的行(含末行结束)。
// 未找到闭合定界符 → ok=false(调用方停止扫描,其余文本按正文处理)。
func skipHeredocBody(cmd string, idx int, delim string) (int, bool) {
	if delim == "" {
		return idx, false // 定界符不可知(如 <<$VAR):停止扫描更安全
	}
	for idx <= len(cmd) {
		end := strings.IndexByte(cmd[idx:], '\n')
		var line string
		if end < 0 {
			line = cmd[idx:]
			idx = len(cmd) + 1
		} else {
			line = cmd[idx : idx+end]
			idx += end + 1
		}
		if strings.TrimSpace(line) == delim || strings.TrimLeft(line, "\t") == delim {
			return idx, true
		}
		if end < 0 {
			break
		}
	}
	return idx, false
}

// ---------- 读路径凭据判定 ----------

// checkShellReadToken 读语义判定:仅凭据类(denyPath / 字面量段),**不做** workspace 归属限制
// —— 否则 shell 里 `cat /etc/hosts`、编译器读 /usr/include 等常规读会被大面积误拦。
func checkShellReadToken(root, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "-" {
		return nil
	}
	if hasShellExpansion(raw) {
		// 落点不可知,但字面量段仍可判定(如 $HOME/.ssh/id_rsa)
		return denyShellSegments(raw)
	}
	if !isFileNameShaped(raw) {
		return nil // 裸词(如 `grep -r credentials .` 的搜索词):不当路径判,避免把普通词误判成凭据
	}
	p := raw
	if strings.HasPrefix(p, "~") {
		exp, ok := expandTilde(p)
		if !ok {
			return denyShellSegments(raw)
		}
		p = exp
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	return denyPath(filepath.Clean(p))
}

// isFileNameShaped 判定读操作数是否具备"文件名形态":含路径分隔或扩展名。
// 裸词在 shell 里既可能是路径也可能是普通参数/搜索模式(`grep -rn id_rsa .` 的搜索词、
// `echo credentials` 的文本),故不按路径判 —— 否则普通词会被当成凭据路径误拦。
// 已知残留面(可接受):工作区内无扩展名的密钥副本(`cat id_rsa`)不做判定;
// 带路径(含 `~/.ssh/...`、`$HOME/.ssh/...`、`.env`)一律判定。
func isFileNameShaped(tok string) bool {
	return strings.ContainsRune(tok, '/') || strings.ContainsRune(tok, '.')
}

// denyShellSegments 按 `/` 段做凭据名判定(变量段本身跳过,其后字面量段仍判定)。
func denyShellSegments(raw string) error {
	for _, seg := range strings.Split(raw, "/") {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		if strings.HasPrefix(seg, "$") || strings.HasPrefix(seg, "`") {
			continue
		}
		// A9:不再要求“含分隔符或点”。此前 `$P/id_rsa`(变量拼出的路径)里的 `id_rsa` 段
		// 因不含点被当裸词跳过 ⇒ 变量拼路径成了现成的绕过手段。三条判据见
		// credentialNameMatch(含通配符前缀判定)。
		if hit, ok := credentialNameMatch(seg); ok {
			return fmt.Errorf("sandbox: 拒绝读取凭据类文件 %s(命中 %s)", seg, hit)
		}
		s := strings.ToLower(seg)
		switch s {
		case ".ssh", ".gnupg", ".aws":
			return fmt.Errorf("sandbox: 拒绝访问用户密钥目录 %s", s)
		}
	}
	return nil
}
