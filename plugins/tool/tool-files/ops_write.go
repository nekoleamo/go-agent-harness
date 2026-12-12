// 本文件:F1 写侧动作 —— 建目录/移动/复制/重命名;跨卷 copy+delete、默认不覆盖、原子落盘。

package toolfiles

import (
	"context"
	"errors"
	"fmt"
	"github.com/nekoleamo/go-agent-harness/sdk"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ── file_mkdir ───────────────────────────────────────────────────

func (f *FilesTool) opMkdir(ctx context.Context, tool string, a opsArgs) (any, error) {
	if strings.TrimSpace(a.Path) == "" {
		return opErr("file_mkdir: 需要 path"), nil
	}
	p, err := f.resolve(ctx, a.Path, true)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	if _, err := os.Lstat(p); err == nil {
		return opErr("目标已存在: %s(要新建请换个名字;只想确保父目录存在的话用 mkdir 的 parents)", p), nil
	} else if !os.IsNotExist(err) {
		return opFail("检查", p, err), nil
	}
	if a.Parents == nil || *a.Parents {
		err = os.MkdirAll(p, 0o755)
	} else {
		err = os.Mkdir(p, 0o755)
		if err != nil && errors.Is(err, fs.ErrNotExist) {
			return opErr("父目录不存在: %s(要么先建,要么传 parents: true)", filepath.Dir(p)), nil
		}
	}
	if err != nil {
		return opFail("建目录", p, err), nil
	}
	f.recordRaw(p, "mkdir", tool, true)
	return map[string]any{"path": p, "created": true}, nil
}

// ── file_move / file_copy / file_rename ──────────────────────────

// srcFor 取并校验源:不存在/是坏链接都要有可行动的文案。
func srcFor(from string) (fs.FileInfo, error) {
	fi, err := os.Lstat(from)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("源不存在: %s", from)
		}
		return nil, err
	}
	return fi, nil
}

// dstIsDirForFile 目标是个已存在的目录、而源不是目录 ⇒ 显式拒并提示怎么写。
//
// 为什么单独拦这一种:overwrite=true 时"用文件替换目录"会先把整棵目录树删掉
// (checkDst 放行 → commitDst 的 RemoveTree)。而"把文件复制到某个目录下"是**极常见**的
// 写法(`to: /sdcard/Download`),模型漏写文件名就会踩到 —— 代价是用户的一整个目录。
// 宁可让它多写一次路径,也不要静默删树。
func dstIsDirForFile(from, to string) error {
	fi, err := os.Lstat(from)
	if err != nil || fi.IsDir() {
		return nil // 源本身是目录:走"替换目录"的正常语义
	}
	ti, err := os.Lstat(to)
	if err != nil || !ti.IsDir() {
		return nil
	}
	return fmt.Errorf("目标是一个已存在的目录: %s(源不是目录);"+
		"想放进去请写全路径(如 %s/%s),否则会把整个目录替换掉",
		to, to, filepath.Base(from))
}

// pathInside 判断 child 是否位于 parent **之内**(含相等)。
// 用于拦"目录移进/复制进它自己里面"这一类自引用:rename 会直接失败,而兜底的递归复制
// 会一路把目录套目录复制到磁盘满(没有这一层守卫,失败模式是"把盘写满"而不是报错)。
func pathInside(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// checkDst 目标占位检查(D2「默认不覆盖」的唯一落点):
//   - 不存在 → 放行;
//   - 存在且未 overwrite → 拒绝,并告诉模型怎么改;
//   - 存在且 overwrite=true → 放行,但**此函数不删它**:删除推迟到落盘提交那一刻
//     (见 copyFile/copyTree 的 commit)。提前删会让"复制失败"把旧目标也赔进去 ——
//     一次失败的操作不该毁掉用户原本就在的文件。
func checkDst(to string, overwrite bool) error {
	_, err := os.Lstat(to)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !overwrite {
		return fmt.Errorf("目标已存在: %s(确认要覆盖就传 overwrite: true,或换一个目标名)", to)
	}
	return nil
}

// commitDst 提交替换:先删旧目标再 rename 临时产物。
//
// 只在**内容已经完整落好**(大小校验过、fsync 过)之后才走到这一步,所以"删旧"这一步
// 失败或崩掉,最坏结果是新文件没就位、旧文件还在 —— 而不是两头都没。
// Windows 上 rename 不能覆盖已存在的文件,故删这一步不是"可选优化"而是必需。
//
// **rename 失败时保留临时文件**:那说明发生了非常规状况(目录权限被改/目录被删等),
// 此时删临时文件等于把"已经写好的新内容"也丢掉 —— 如实报出路径,让人能把它拾回来。
func commitDst(tmp, to string) error {
	if _, err := os.Lstat(to); err == nil {
		if err := sdk.RemoveTree(to); err != nil {
			return fmt.Errorf("提交替换失败(删不掉旧目标 %s): %w", to, err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(tmp, to); err != nil {
		return fmt.Errorf("提交替换失败(新内容已完整写好,留在 %s): %w", tmp, err)
	}
	return nil
}

// renameHook = os.Rename 的注入点(单测用它模拟跨卷 EXDEV;生产恒为 os.Rename)。
var renameHook = os.Rename

// moveAny 移动:**先试 rename(同卷最快、原子),失败则 copy+校验+提交+删源**。
//
// 为什么必须兜底 copy(D3):`/sdcard` → `$GAH_HOME`、macOS 外置卷、Windows 跨盘一律 EXDEV,
// 只 rename 的实现 100% 会在这些场景失败或丢文件。copy 失败**保留源文件**,绝不两头都没。
// 返回值 crossDevice=true 表示走的是复制路径(工具结果里如实告诉模型"这是跨设备移动")。
func moveAny(from, to string) (crossDevice bool, err error) {
	if err := renameHook(from, to); err == nil {
		return false, nil
	}
	renameErr := err
	if err := copyAny(from, to); err != nil {
		return true, fmt.Errorf("跨设备移动失败(rename: %v): %w;**源文件仍在原处未删**", renameErr, err)
	}
	if err := sdk.RemoveTree(from); err != nil {
		return true, fmt.Errorf("已复制到 %s,但删源失败(两边都有,请手工确认): %w", to, err)
	}
	return true, nil
}

// copyAny 复制(文件/目录)。dst 的存在性由调用方 checkDst 处理掉。
func copyAny(from, to string) error {
	fi, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if fi.Mode().IsRegular() {
		return copyFile(from, to, fi)
	}
	if fi.IsDir() {
		return copyTree(from, to, fi)
	}
	// 符号链接与特殊文件(fifo/socket/设备)**不猜**。猜错的后果不对称:
	//  · 对符号链接 os.Open 会跟到目标,把目标内容复制成普通文件(模型看到的是"复制成功了",
	//    而链接关系已经没了)—— 更糟的是随后的体积校验必然失败,报一句与事实无关的错;
	//  · 对 fifo,os.Open 会**永久阻塞**(没有写端),整个回合卡死。
	// 移动这两类东西不需要复制,rename 本身就行,所以出路是明确的。
	return fmt.Errorf("%s 不是普通文件或目录(符号链接/设备/fifo/socket);"+
		"复制这类目标请改用 file_move(同一设备内),或先让模型说明要的是链接还是内容",
		filepath.Base(from))
}

// copyFile 文件复制:**同目录临时文件 → fsync → 校验大小 → 提交替换**。
// 中途任何失败都清掉临时文件,绝不把半截文件留在目标位置(D2「写一律原子」)。
func copyFile(from, to string, fi fs.FileInfo) error {
	tmp, err := os.CreateTemp(filepath.Dir(to), "."+filepath.Base(to)+".gah-tmp-*")
	if err != nil {
		return fmt.Errorf("在目标目录建临时文件失败: %w", err)
	}
	name := tmp.Name()
	defer func() {
		if name != "" {
			_ = os.Remove(name)
		}
	}()
	src, err := os.Open(from)
	if err != nil {
		tmp.Close()
		return err
	}
	_, cerr := io.Copy(tmp, src)
	src.Close()
	if cerr == nil {
		cerr = tmp.Sync()
	}
	if cerr2 := tmp.Close(); cerr == nil {
		cerr = cerr2
	}
	if cerr != nil {
		return fmt.Errorf("复制 %s → %s: %w", from, to, cerr)
	}
	// 校验大小:不校验的话,「复制成功但文件被截断」这类问题要等到用户打开文件才发现。
	got, err := os.Stat(name)
	if err != nil {
		return fmt.Errorf("复制校验(读临时文件大小)失败: %w", err)
	}
	if got.Size() != fi.Size() {
		return fmt.Errorf("复制校验失败:源 %d 字节,落地 %d 字节(未替换目标,源文件未动)", fi.Size(), got.Size())
	}
	// 权限与时间尽力保留(失败不致命:内容已经对了)。
	if err := os.Chmod(name, fi.Mode().Perm()); err != nil {
		fmt.Fprintf(os.Stderr, "tool-files: 保留权限位失败 %s: %v\n", to, err)
	}
	if err := os.Chtimes(name, fi.ModTime(), fi.ModTime()); err != nil {
		fmt.Fprintf(os.Stderr, "tool-files: 保留修改时间失败 %s: %v\n", to, err)
	}
	if err := commitDst(name, to); err != nil {
		return err
	}
	name = "" // 已落位:不再清理
	return nil
}

// copyTree 目录复制:**先落到同级临时目录,再整体换名**(与文件复制同一个提交口径)。
//
// 为什么不逐项写进目标目录:那会让"覆盖一个已存在的目录"变成**合并** —— 目标里源没有的
// 旧文件会原封不动留下,而调用方(模型)以为自己拿到的是源的一份拷贝。先在临时目录里拼出
// 完整的一棵,再一次性换名,失败/中断最多影响临时目录。
func copyTree(from, to string, fi fs.FileInfo) error {
	parent := filepath.Dir(to)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(parent, "."+filepath.Base(to)+".gah-tmp-*")
	if err != nil {
		return fmt.Errorf("在目标目录建临时目录失败: %w", err)
	}
	defer func() { _ = sdk.RemoveTree(staging) }() // 换名成功后 RemoveTree 是空操作
	if err := fillTree(from, staging); err != nil {
		return err
	}
	// 目录的权限(含 setgid 之类)搬过来;失败只提示:内容已经对了。
	if err := os.Chmod(staging, fi.Mode().Perm()); err != nil {
		fmt.Fprintf(os.Stderr, "tool-files: 保留目录权限位失败 %s: %v\n", to, err)
	}
	return commitDst(staging, to)
}

// fillTree 把 from 的内容逐项填进已存在的 dst 目录(不碰 dst 自身)。
func fillTree(from, dst string) error {
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, e := range entries {
		src := filepath.Join(from, e.Name())
		dst := filepath.Join(dst, e.Name())
		info, err := e.Info()
		if err != nil {
			return err
		}
		switch {
		case info.Mode().IsRegular():
			if err := copyFile(src, dst, info); err != nil {
				return err
			}
		case info.IsDir():
			if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
				return err
			}
			if err := fillTree(src, dst); err != nil {
				return err
			}
		default:
			// 与 copyAny 同一口径:符号链接/特殊文件不猜(见那里的理由)
			return fmt.Errorf("%s 不是普通文件或目录(符号链接/设备/fifo/socket);"+
				"目录复制不处理这类条目(要整体搬动请用 file_move)", src)
		}
	}
	return nil
}

func (f *FilesTool) opMove(ctx context.Context, tool string, a opsArgs) (any, error) {
	if strings.TrimSpace(a.From) == "" || strings.TrimSpace(a.To) == "" {
		return opErr("file_move: 需要 from 与 to"), nil
	}
	// 源侧按**写**裁决:移动会删掉源(只按读裁决会让 read-only 档下移动"看起来合法")。
	from, err := f.resolve(ctx, a.From, true)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	to, err := f.resolve(ctx, a.To, true)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	if from == to {
		return opErr("源与目标是同一路径,无需移动: %s", from), nil
	}
	fi, err := srcFor(from)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	if fi.IsDir() && pathInside(from, to) {
		return opErr("不能把目录移进它自己里面: %s → %s"+
			"(源目录包含目标 ⇒ 复制/移动会无限递归,直到磁盘写满)", from, to), nil
	}
	if err := dstIsDirForFile(from, to); err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	if err := checkDst(to, a.Overwrite); err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	cross, err := moveAny(from, to)
	if err != nil {
		return opFail("移动", from+" → "+to, err), nil
	}
	f.recordRaw(to, "move", tool, true)
	f.recordRaw(from, "move", tool, false)
	res := map[string]any{"from": from, "to": to, "cross_device": cross}
	if cross {
		res["note"] = "跨设备移动:走的是复制+删除(源与目标不在同一文件系统)"
	}
	return res, nil
}

func (f *FilesTool) opCopy(ctx context.Context, tool string, a opsArgs) (any, error) {
	if strings.TrimSpace(a.From) == "" || strings.TrimSpace(a.To) == "" {
		return opErr("file_copy: 需要 from 与 to"), nil
	}
	from, err := f.resolve(ctx, a.From, false)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	to, err := f.resolve(ctx, a.To, true)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	if from == to {
		return opErr("源与目标是同一路径: %s", from), nil
	}
	fi, err := srcFor(from)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	if fi.IsDir() && pathInside(from, to) {
		return opErr("不能把目录复制进它自己里面: %s → %s"+
			"(源目录包含目标 ⇒ 复制会无限递归,直到磁盘写满)", from, to), nil
	}
	if err := dstIsDirForFile(from, to); err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	if err := checkDst(to, a.Overwrite); err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	if err := copyAny(from, to); err != nil {
		return opFail("复制", from+" → "+to, err), nil
	}
	f.recordRaw(to, "copy", tool, true)
	return map[string]any{"from": from, "to": to, "bytes": fi.Size()}, nil
}

// validBaseName 重命名的新名:单个文件名,不带任何分隔符。
func validBaseName(name string) error {
	switch {
	case strings.TrimSpace(name) == "":
		return fmt.Errorf("name 不能为空")
	case name == "." || name == "..":
		return fmt.Errorf("name 不能是 %s", name)
	case strings.ContainsAny(name, `/\`):
		return fmt.Errorf("name 只是**文件名**,不能带路径分隔符(要换目录请用 file_move): %s", name)
	case strings.ContainsRune(name, 0):
		return fmt.Errorf("name 含非法字符")
	case len(name) > 255:
		return fmt.Errorf("name 太长(%d 字节)", len(name))
	}
	return nil
}

func (f *FilesTool) opRename(ctx context.Context, tool string, a opsArgs) (any, error) {
	if strings.TrimSpace(a.Path) == "" {
		return opErr("file_rename: 需要 path"), nil
	}
	if err := validBaseName(a.Name); err != nil {
		return opErr("file_rename: %v", err), nil
	}
	p, err := f.resolve(ctx, a.Path, true)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	if _, err := srcFor(p); err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	to := filepath.Join(filepath.Dir(p), a.Name)
	if to == p {
		return opErr("新名与原名相同: %s", a.Name), nil
	}
	if err := checkDst(to, a.Overwrite); err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	if err := renameHook(p, to); err != nil {
		// 同目录改名不该 EXDEV;真出现了也走复制路径,别把"改个名"变成数据丢失。
		if cross, cerr := moveAny(p, to); cerr != nil {
			return opFail("重命名", p+" → "+to, cerr), nil
		} else if cross {
			return opErr("重命名 %s → %s 走了跨设备复制路径(异常:同目录改名本不该跨设备)", p, to), nil
		}
	}
	f.recordRaw(to, "rename", tool, true)
	f.recordRaw(p, "rename", tool, false)
	return map[string]any{"from": p, "to": to}, nil
}
