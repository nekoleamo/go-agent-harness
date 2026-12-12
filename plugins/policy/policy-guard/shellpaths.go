// shell 命令路径裁决(R10 ①):workspace-write 档下约束 shell 命令的**显式写目标**。
//
// 背景:路径沙箱此前只裁决 file_* 类工具的参数(见 sandbox.go CheckToolCall),
// shell 命令文本可写任意路径,只能靠危险模式 + 审批档兜底。shell 没有结构化 AST,
// 本文件用保守的**显式目标扫描**把"能可靠指认的写"纳入沙箱:
//
//   - 重定向目标(`>` `>>` `&>` `<>`、fd 前缀 `2>`);
//   - 写命令的路径操作数(rm/rmdir/unlink/mv/mkdir/touch/truncate/shred/chmod/
//     chown/chgrp/tee;cp/install/ln/rsync 的末位目标;sed -i;dd of=;
//     tar 的 -C 与创建态 -f;unzip -d);
//   - 输出型 flag 与安装目标(curl -o/--output、wget -O/--output-document、
//     gcc/clang/cc/c++/g++/ld -o、go build|install -o、pip install -t/--target、
//     npm install --prefix);
//   - git clone 的位置目标(第二操作数;只给 URL 时落 cwd);
//   - 工具专属输出旗标与写操作数(第二轮扩展):sort -o、patch -o/-d、`go test` 的
//     profile/-trace 系列、gcc/clang -MF|-MJ、pip --cache-dir 与 download -d/--dest、
//     npm --cache、cargo --target-dir|--root、cmake -B|--build|--prefix、split 输出前缀、
//     tar 旧式旗标簇(`tar czf <归档>`,无横线形态)、zip/7z 归档路径与 7z -o<dir>、
//     mktemp -p|--tmpdir 与模板、find 的 -exec|-execdir 内部命令与 -delete|-fprint|-fls;
//   - 一层嵌套(bash -c "..." / sh -c / zsh -c / dash -c / ksh -c / eval "...")。
//
// 无法裁决的写形态(变量/命令替换、cd 到工作区之外后的相对路径)显式拒绝,不做乐观放行;
// 通配符按"首个通配段之前的前缀"裁决(前缀是目标的祖先目录,裁决安全)。
//
// 明确边界(不做过度宣称):
//   - 仍不在覆盖内:编译器/包管理器的**缓存根**(由 tool-shell 的环境 jail 收敛到
//     $GAH_HOME/jail,见 plugins/tool/tool-shell/jail.go)、命令包装器(ccache/make 等)、
//     解释器内部写(`python3 -c "open('/x','w')"`)、重定向到 cwd 的简写(`curl -O`)、
//     环境变量指定的落点(GOPATH/CARGO_TARGET_DIR/XDG_* 等,由 jail 收敛)、
//     构建系统自选落点(`make install`、`cmake --install` 不给 --prefix 时的 CMAKE_INSTALL_PREFIX)、
//     find -exec 内再套包装器的落点 —— 这一层仍由审批档(危险模式 + 工具级名单)兜底;
//   - 读路径只做凭据类判定(denyPath / 字面量段),**不做** workspace 归属限制:
//     否则 `cat /etc/hosts`、编译器读 /usr/include、`ls /tmp` 之类常规操作会被大面积误拦;
//   - 命令文本经变量间接构造(如 `CMD='rm -rf /tmp/x'; $CMD`)不在覆盖内:文本级危险模式审批仍有兜底;
//   - 非 shell 执行器(run_code / lisp_eval)不经本路径(命令体不是 shell 文本)。
package policyguard

import (
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// shellWinSemantics 命令文本按 Windows/MSYS 语义解释。变量而非常量:单测需在非 Windows
// 机器上覆盖该分支(沿用 kernel.go 的 sandboxExec 惯例)。
var shellWinSemantics = runtime.GOOS == "windows"

// winRootRelativePath 判定 Windows 上的 **MSYS 根相对路径**(`/c/foo`、`/tmp/x`、`/usr/bin`)。
//
// 为什么必须单独处理:go 的 filepath 在 Windows 上把这些路径当**相对路径**
// (无卷名 → IsAbs=false),`filepath.Join(root, "/tmp/x")` 会算成 `<root>\tmp\x` ——
// 裁决层“以为”落在工作区内,而 MSYS 实际写到 `C:\Users\…\AppData\Local\Temp\x`,
// 即最危险的静默击穿(判为区内 → 放行 → 实际写到区外)。
// 处理:写语义下一律按**不可裁决**拒绝(与变量/命令替换同一处置);读语义不阻断。
// UNC(`\\srv\share\x`)带卷名,不走本分支(真机需单独复核)。
func winRootRelativePath(raw string) bool {
	if !shellWinSemantics || filepath.VolumeName(raw) != "" {
		return false
	}
	return strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\")
}

// shellPath 命令行中识别出的一个路径操作数。
// Unresolvable 表示无法可靠解析:含变量/命令替换,或相对路径但当前目录已不可确定
// (前置 cd 到工作区之外)——写语义下必须显式拒绝;读语义下退化到字面量段凭据判定。
type shellPath struct {
	Path         string
	Write        bool
	Unresolvable bool
}

// shellCmdPaths 扫描 shell 命令行,返回识别出的路径操作数(按出现顺序去重)。
// 工作区根取进程当前目录(纯扫描/单测入口);真实裁决请走 CheckShellCommand(带沙箱 root)。
func shellCmdPaths(cmd string) []shellPath {
	return shellCmdPathsRoot(cmd, 0, "")
}

// shellCmdPathsRoot root = 工作区根(root 为空 = 以进程 cwd 为根,仅用于纯扫描);
// depth = 嵌套展开深度(只展开一层,防病态输入无限递归)。
func shellCmdPathsRoot(cmd string, depth int, root string) []shellPath {
	if strings.TrimSpace(cmd) == "" {
		return nil
	}
	var (
		out     []shellPath
		words   []string
		wantTgt bool
		wantWr  bool
		heredoc bool
		cwdOK   = true // 相对路径是否仍可定位在工作区内(初始 cwd = 工作区根)
		parens  []bool // 子 shell 深度栈:`)` 时恢复
	)
	flush := func() {
		if len(words) == 0 {
			return
		}
		next, paths := classifyShellCommand(words, root, cwdOK, depth)
		cwdOK = next
		out = append(out, paths...)
		words = words[:0]
	}
	for _, tk := range scanShell(cmd) {
		switch tk.kind {
		case tokHeredoc:
			heredoc = true // 下一个词是定界符,不是路径
		case tokWriteRedir:
			wantTgt, wantWr = true, true
		case tokReadRedir:
			wantTgt, wantWr = true, false
		case tokFdDup:
			// fd 复制(2>&1 等):无路径目标
		case tokSep, tokPipe:
			if tk.kind == tokSep {
				switch tk.text {
				case "(":
					flush()
					parens = append(parens, cwdOK)
				case ")":
					flush() // 先判定子 shell 内最后一个命令,再恢复 cwd 判定
					if n := len(parens); n > 0 {
						cwdOK = parens[n-1]
						parens = parens[:n-1]
					}
				default:
					flush()
				}
				continue
			}
			flush()
		case tokWord:
			if heredoc {
				heredoc = false
				continue
			}
			if wantTgt {
				wantTgt = false
				if pth, ok := makeShellPath(tk.text, wantWr, cwdOK, root); ok {
					out = append(out, pth)
				}
				continue
			}
			words = append(words, tk.text)
		}
	}
	flush()
	return dedupeShellPaths(out)
}

// makeShellPath 把原始 token 转成待裁决的路径;ok=false 表示该 token 无需裁决
// (空、`-`、伪设备)。write 语义下做归一(通配前缀 / `~` 展开 / 相对根);读语义下
// 保留字面量(凭据判定按字面量段进行,故变量不阻断判定)。
func makeShellPath(raw string, write, cwdOK bool, root string) (shellPath, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "-" {
		return shellPath{}, false
	}
	if isDevicePath(raw) {
		return shellPath{}, false // /dev/null 等:写它不构成文件系统变更
	}
	if !write {
		return shellPath{Path: raw, Unresolvable: hasShellExpansion(raw)}, true
	}
	if hasShellExpansion(raw) || strings.ContainsAny(raw, "{}") {
		// 变量/命令替换/占位符(xargs -I{} 的 {}、brace expansion):落点不可静态确定
		return shellPath{Path: raw, Write: true, Unresolvable: true}, true
	}
	if head, isGlob := globHead(raw); isGlob {
		raw = head
		if raw == "" {
			raw = "." // 纯通配(如 *.log):裁决当前目录
		}
	}
	if strings.HasPrefix(raw, "~") {
		exp, ok := expandTilde(raw)
		if !ok {
			return shellPath{Path: raw, Write: true, Unresolvable: true}, true
		}
		raw = exp
	}
	if winRootRelativePath(raw) {
		// Windows/MSYS 根相对路径:filepath 视为相对,但 MSYS 会解析到别的绝对位置(见函数注释)
		return shellPath{Path: raw, Write: true, Unresolvable: true}, true
	}
	if !filepath.IsAbs(raw) && !cwdOK {
		// 前置 cd 到工作区之外:相对路径落点未知 → 不乐观放行
		return shellPath{Path: raw, Write: true, Unresolvable: true}, true
	}
	return shellPath{Path: raw, Write: true}, true
}

// dedupeShellPaths 去重(Path+Write 相同视为同一目标;保留首次出现的判定)。
func dedupeShellPaths(in []shellPath) []shellPath {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]shellPath, 0, len(in))
	for _, p := range in {
		key := p.Path
		if p.Write {
			key = "w:" + key
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	return out
}

// ---------- 命令级分类 ----------

// classifyShellCommand 判定单条命令的路径操作数,并返回其后的相对路径可定位性(nextCwdOK)。
func classifyShellCommand(words []string, root string, cwdOK bool, depth int) (bool, []shellPath) {
	bin, args := stripShellPrefixes(words[0], words[1:])
	if bin == "" {
		return cwdOK, nil
	}
	name := filepath.Base(bin)
	if depth == 0 {
		if inner, ok := nestedShellCommand(name, args); ok {
			return cwdOK, shellCmdPathsRoot(inner, depth+1, root)
		}
	}
	if name == "cd" {
		return cdTargetInside(args, root, cwdOK), nil
	}
	switch name {
	case "dd":
		return cwdOK, ddPaths(args, root, cwdOK)
	case "tar":
		return cwdOK, tarPaths(args, root, cwdOK)
	case "unzip":
		return cwdOK, unzipPaths(args, root, cwdOK)
	case "sed":
		return cwdOK, sedPaths(args, root, cwdOK)
	case "cp", "install", "ln", "rsync":
		return cwdOK, lastWritePaths(args, root, cwdOK)
	case "rm", "rmdir", "unlink", "mkdir", "touch", "truncate", "shred",
		"chmod", "chown", "chgrp", "tee", "mv":
		return cwdOK, writePaths(operandWords(args), root, cwdOK)
	case "curl":
		return cwdOK, outputFlagPaths(args, root, cwdOK, "-o", "--output")
	case "wget":
		return cwdOK, outputFlagPaths(args, root, cwdOK, "-O", "--output-document")
	case "sort":
		return cwdOK, outputFlagPaths(args, root, cwdOK, "-o", "--output")
	case "gcc", "cc", "clang", "c++", "g++", "ld":
		return cwdOK, outputFlagPaths(args, root, cwdOK, "-o", "--output", "-MF", "-MJ")
	case "go":
		return cwdOK, goPaths(args, root, cwdOK)
	case "pip", "pip3":
		return cwdOK, pipPaths(args, root, cwdOK)
	case "npm":
		return cwdOK, npmPaths(args, root, cwdOK)
	case "cargo":
		return cwdOK, cargoPaths(args, root, cwdOK)
	case "cmake":
		return cwdOK, cmakePaths(args, root, cwdOK)
	case "git":
		return cwdOK, gitPaths(args, root, cwdOK)
	case "patch":
		return cwdOK, patchPaths(args, root, cwdOK)
	case "split":
		return cwdOK, splitPaths(args, root, cwdOK)
	case "mktemp":
		return cwdOK, mktempPaths(args, root, cwdOK)
	case "find":
		return cwdOK, findPaths(args, root, cwdOK)
	case "zip", "7z", "7za", "7zr":
		return cwdOK, archiverPaths(name, args, root, cwdOK)
	}
	// 其余命令(含 grep/python3 等):路径操作数按读语义判定。
	return cwdOK, readPaths(operandWords(args))
}

// prefixValueFlags 前缀命令的取值型 flag(取值要紧随其后,剥离时须一并跳过)。
var prefixValueFlags = map[string]map[string]bool{
	"sudo":    {"-u": true, "-g": true, "-p": true, "-C": true, "-h": true, "-R": true, "-T": true, "-U": true},
	"doas":    {},
	"command": {},
	"env":     {"-u": true, "-C": true, "-S": true},
	"nice":    {"-n": true},
	"stdbuf":  {"-i": true, "-o": true, "-e": true},
	"xargs":   {"-I": true, "-i": true, "-n": true, "-P": true, "-s": true, "-L": true, "-E": true, "-d": true, "-a": true},
	"time":    {"-o": true, "-f": true},
	"nohup":   {},
	"exec":    {},
	"setsid":  {},
	"builtin": {},
	"timeout": {"-s": true, "-k": true},
}

// prefixSkipOperand 首位操作数是前缀自身取值(而非命令名)的前缀命令(如 `timeout 5 <cmd>`)。
var prefixSkipOperand = map[string]bool{"timeout": true}

// stripShellPrefixes 剥离 sudo/env/nohup/time/xargs 等前缀,取真实命令名。
// 不剥离的话 `sudo rm -rf /tmp/x` 会被当成未知命令按读语义放行(写目标漏判)。
func stripShellPrefixes(bin string, args []string) (string, []string) {
	for i := 0; i < 4 && bin != ""; i++ {
		vals, ok := prefixValueFlags[filepath.Base(bin)]
		if !ok {
			return bin, args
		}
		j := 0
		for j < len(args) {
			w := args[j]
			if w == "--" {
				j++
				break
			}
			if isAssignment(w) { // env FOO=1 cmd ...
				j++
				continue
			}
			if !strings.HasPrefix(w, "-") {
				break
			}
			if strings.Contains(w, "=") { // --foo=bar 自带取值
				j++
				continue
			}
			base := w
			j++
			if vals[base] {
				j++ // 该 flag 带独立取值(如 sudo -u root)
			}
		}
		if name := filepath.Base(bin); prefixSkipOperand[name] && j < len(args) && !strings.HasPrefix(args[j], "-") {
			j++ // timeout 5 <cmd>:跳过时长操作数
		}
		if j >= len(args) {
			return "", nil
		}
		bin, args = args[j], args[j+1:]
	}
	return bin, args
}

// nestedShellCommand 一层嵌套:bash -c "..." / eval "..."。
func nestedShellCommand(name string, args []string) (string, bool) {
	switch name {
	case "bash", "sh", "zsh", "dash", "ksh":
		for i, w := range args {
			if w == "-c" || w == "--command" {
				if i+1 < len(args) {
					return args[i+1], true
				}
				return "", true
			}
		}
		return "", false
	case "eval":
		inner := strings.Join(operandWords(args), " ")
		return inner, inner != ""
	}
	return "", false
}

// cdTargetInside 判定 cd 之后相对路径是否仍可定位在工作区内:
//   - 裸 cd(→ HOME)/ 绝对路径 / `~` / 含变量:按 root 归属判定(不可知则保守 false);
//   - 相对路径不含 `..`:不越出当前目录树,沿用当前判定;
//   - 相对路径含 `..`:可能越界,保守 false。
func cdTargetInside(args []string, root string, cwdOK bool) bool {
	target := ""
	for _, w := range args {
		if strings.HasPrefix(w, "-") {
			continue // cd -P / cd - 等
		}
		target = w
		break
	}
	if target == "" {
		home := sdk.UserHome()
		if home == "" || root == "" {
			return false
		}
		return pathWithin(root, home)
	}
	if hasShellExpansion(target) {
		return false
	}
	if head, isGlob := globHead(target); isGlob {
		target = head
		if target == "" {
			target = "."
		}
	}
	if strings.HasPrefix(target, "~") {
		exp, ok := expandTilde(target)
		if !ok {
			return false
		}
		target = exp
	}
	if filepath.IsAbs(target) {
		if root == "" {
			return false
		}
		return pathWithin(root, target)
	}
	if strings.Contains(target, "..") {
		return false
	}
	return cwdOK
}

// ---------- 各命令的路径操作数 ----------

// operandWords 取非 flag、非赋值形态的操作数(flag 取值不特判:取值作为词出现时按相对路径落在工作区内,不产生误拦)。
func operandWords(args []string) []string {
	out := make([]string, 0, len(args))
	for _, w := range args {
		if w == "" || w == "--" || strings.HasPrefix(w, "-") || isAssignment(w) {
			continue
		}
		out = append(out, w)
	}
	return out
}

// isAssignment 判定 shell 赋值形态词(env FOO=1 / FOO=bar cmd)。
func isAssignment(w string) bool {
	k := strings.IndexByte(w, '=')
	if k <= 0 {
		return false
	}
	for i := 0; i < k; i++ {
		c := w[i]
		if c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (i > 0 && c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}

func writePaths(ops []string, root string, cwdOK bool) []shellPath {
	var out []shellPath
	for _, w := range ops {
		if pth, ok := makeShellPath(w, true, cwdOK, root); ok {
			out = append(out, pth)
		}
	}
	return out
}

func readPaths(ops []string) []shellPath {
	var out []shellPath
	for _, w := range ops {
		if pth, ok := makeShellPath(w, false, true, ""); ok {
			out = append(out, pth)
		}
	}
	return out
}

// lastWritePaths cp/install/ln/rsync:末位操作数是写目标,其余按读语义。
func lastWritePaths(args []string, root string, cwdOK bool) []shellPath {
	ops := operandWords(args)
	if len(ops) == 0 {
		return nil
	}
	out := readPaths(ops[:len(ops)-1])
	if pth, ok := makeShellPath(ops[len(ops)-1], true, cwdOK, root); ok {
		out = append(out, pth)
	}
	return out
}

// sedPaths 仅 `-i/--in-place` 态产生写;首个非 flag 操作数是脚本,不是路径。
func sedPaths(args []string, root string, cwdOK bool) []shellPath {
	inPlace := false
	for _, w := range args {
		if w == "-i" || w == "--in-place" || strings.HasPrefix(w, "-i.") || strings.HasPrefix(w, "--in-place=") {
			inPlace = true
		}
	}
	if !inPlace {
		return readPaths(operandWords(args))
	}
	ops := operandWords(args)
	if len(ops) > 0 {
		ops = ops[1:] // 跳过 sed 脚本
	}
	return writePaths(ops, root, cwdOK)
}

// ddPaths 只认 of=(写)与 if=(读);bs=/count= 等非路径。
func ddPaths(args []string, root string, cwdOK bool) []shellPath {
	var out []shellPath
	for _, w := range args {
		switch {
		case strings.HasPrefix(w, "of="):
			if pth, ok := makeShellPath(strings.TrimPrefix(w, "of="), true, cwdOK, root); ok {
				out = append(out, pth)
			}
		case strings.HasPrefix(w, "if="):
			if pth, ok := makeShellPath(strings.TrimPrefix(w, "if="), false, true, ""); ok {
				out = append(out, pth)
			}
		}
	}
	return out
}

// tarPaths `-C/--directory` 是写目标;`-f/--file` 在创建态(-c/--create)是写,解包态是读;
// 旧式**无横线旗标簇**(`tar czf a.tgz .`)同样按旗标处理(tar 的取值与旗标簇分词:
// f=归档、C=目录,取簇后紧随的那个词)。
func tarPaths(args []string, root string, cwdOK bool) []shellPath {
	create := false
	for _, w := range args {
		if w == "--create" {
			create = true
			continue
		}
		if strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && strings.ContainsAny(w[1:], "c") {
			create = true
		}
	}
	// 旧式旗标簇:首位是不带横线的全字母词(tar 必须给旗标,故不会把普通文件名误当簇)。
	bundleAt, bundle := -1, ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") && isAlphaWord(args[0]) {
		bundleAt, bundle = 0, args[0]
		if strings.ContainsRune(bundle, 'c') {
			create = true
		}
	}
	var out []shellPath
	add := func(v string, write bool) {
		if pth, ok := makeShellPath(v, write, cwdOK, root); ok {
			out = append(out, pth)
		}
	}
	for i := 0; i < len(args); i++ {
		w := args[i]
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch {
		case i == bundleAt:
			for k := 0; k < len(bundle); k++ {
				switch bundle[k] {
				case 'f':
					if v := next(); v != "" {
						add(v, create)
					}
				case 'C':
					if v := next(); v != "" {
						add(v, true)
					}
				}
			}
		case w == "-C" || w == "--directory":
			if v := next(); v != "" {
				add(v, true)
			}
		case strings.HasPrefix(w, "--directory="):
			add(strings.TrimPrefix(w, "--directory="), true)
		case strings.HasPrefix(w, "-C"):
			add(strings.TrimPrefix(w, "-C"), true)
		case w == "-f" || w == "--file":
			if v := next(); v != "" {
				add(v, create)
			}
		case strings.HasPrefix(w, "--file="):
			add(strings.TrimPrefix(w, "--file="), create)
		case strings.HasPrefix(w, "--"):
			// 其它长 flag:不进 operands,已由上面两个分支处理取值形态
		case strings.HasPrefix(w, "-") && len(w) > 1:
			body := w[1:]
			for k := 0; k < len(body); k++ {
				switch body[k] {
				case 'C':
					if rest := body[k+1:]; rest != "" {
						add(rest, true)
					} else if v := next(); v != "" {
						add(v, true)
					}
					k = len(body)
				case 'f':
					if rest := body[k+1:]; rest != "" {
						add(rest, create)
					} else if v := next(); v != "" {
						add(v, create)
					}
					k = len(body)
				}
			}
		}
	}
	// 归档名/成员名等非 flag 词按读语义(解包态读归档;-C 已单独判定)
	return append(out, readPaths(operandWords(args))...)
}
