// 本文件:F1 回收站 —— 删除入回收站/列出/恢复,保留份数与总量按工作根分区。

package toolfiles

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/nekoleamo/go-agent-harness/sdk"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ── file_delete / 回收站 ──────────────────────────────────────────

// trashMeta 回收站条目的原路径信息(删掉条目目录后元数据就没了,恢复要靠它)。
type trashMeta struct {
	Original  string    `json:"original"`
	DeletedAt time.Time `json:"deleted_at"`
	Size      int64     `json:"size"`
	SizeKnown bool      `json:"size_known"`
}

// trashProjectKey 回收站分区键:按**本次工作根**分目录,避免不同项目的删除物混在一处。
func (f *FilesTool) trashProjectKey(ctx context.Context) string {
	base := ""
	if h, ok := sdk.SandboxHintOf(ctx); ok {
		base = h.Root
	}
	if base == "" && f.sb != nil {
		base = f.sb.Root()
	}
	if base == "" {
		home := sdk.Home()
		if home == "" {
			home = "gah"
		}
		base = home
	}
	return trashKeyFor(base)
}

// trashKeyFor 给定一个根算分区键(名 = 净化后的基名 + 短哈希,哈希取自完整路径)。
//
// **刻意与 trashProjectKey 分开**:按路径筛选回收站时要用"那个路径自己的 key",
// 而不是"当前工作根的 key" —— 两者混用会让筛选恒为空(模型看到"回收站里什么都没有",
// 而条目其实就在里面)。这是上一版的真缺陷。
func trashKeyFor(base string) string {
	base = filepath.Clean(base)
	sum := sha256.Sum256([]byte(base))
	safe := sanitizeName(filepath.Base(base))
	if safe == "" {
		safe = "root"
	}
	return safe + "-" + hex.EncodeToString(sum[:3])
}

func sanitizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 24 {
		out = out[:24]
	}
	return out
}

// trashEntryName 回收站条目名:时间戳前缀让"按名字倒序 = 按时间倒序"成立(与 roles/skills 同口径)。
func trashEntryName(orig string) string {
	stem := sanitizeName(filepath.Base(orig))
	if stem == "" {
		stem = "entry"
	}
	rnd := make([]byte, 2)
	if _, err := rand.Read(rnd); err != nil {
		rnd = []byte{0, 0}
	}
	prefix := time.Now().UTC().Format("20060102T150405Z")
	return prefix + "-" + hex.EncodeToString(rnd) + "-" + stem
}

func (f *FilesTool) trashDirFor(ctx context.Context) string {
	return filepath.Join(sdk.TrashDir(), f.trashProjectKey(ctx))
}

// trashPut 移入回收站:落点 $GAH_HOME/trash/<project-key>/<时间戳>-<原名>,并写元数据。
// 跨卷同样安全(移动到数据根多为跨设备):走 moveAny 的 copy+delete。
func (f *FilesTool) trashPut(ctx context.Context, p string) (entry string, abs string, err error) {
	dir := f.trashDirFor(ctx)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", fmt.Errorf("建回收站目录 %s 失败: %w", dir, err)
	}
	for i := 0; i < 8; i++ { // 同毫秒 + 同名(目录)时靠随机后缀区分
		entry = trashEntryName(p)
		abs = filepath.Join(dir, entry)
		if _, err := os.Lstat(abs); os.IsNotExist(err) {
			break
		}
		entry, abs = "", ""
	}
	if entry == "" {
		return "", "", fmt.Errorf("回收站里找不到可用条目名(目录 %s)", dir)
	}
	if _, err := moveAny(p, abs); err != nil {
		return "", "", err
	}
	var size int64
	known := false
	if fi, err := os.Lstat(abs); err == nil && fi.Mode().IsRegular() {
		size, known = fi.Size(), true
	}
	meta := trashMeta{Original: p, DeletedAt: time.Now(), Size: size, SizeKnown: known}
	if b, err := json.Marshal(meta); err == nil {
		if err := writeFileAtomic(filepath.Join(dir, entry+trashMetaSuffix), b); err != nil {
			fmt.Fprintf(os.Stderr, "tool-files: 回收站元数据写入失败(%s 的原路径将无法自动还原): %v\n", p, err)
		}
	}
	pruneTrash(dir)
	return entry, abs, nil
}

// writeFileAtomic 同目录临时文件 + rename(D2:写一律原子)。
// 目标已存在时先删:Windows 上 rename 覆盖不了已存在文件(回收站元数据重写会走到这里)。
func writeFileAtomic(path string, b []byte) error {
	tmp := path + ".gah-tmp"
	fh, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := fh.Write(b); err != nil {
		fh.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := fh.Sync(); err != nil {
		fh.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := fh.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if _, err := os.Lstat(path); err == nil {
		if err := sdk.RemoveTree(path); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// pruneTrash 只保留最近 trashKeep 份(名字倒序 = 时间倒序;对齐 roles/skills 的 maxTrashKeep)。
// 条目**可能是文件也可能是目录**(删单个文件最常见),两者都算一份;元数据文件不单独计份。
// 淘汰失败只提示不阻断:删除本身已经成功,回收站轮转不该被当成删除失败。
func pruneTrash(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), trashMetaSuffix) {
			continue
		}
		names = append(names, e.Name())
	}
	if len(names) <= trashKeep {
		return
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	for _, n := range names[trashKeep:] {
		if err := sdk.RemoveTree(filepath.Join(dir, n)); err != nil {
			fmt.Fprintf(os.Stderr, "tool-files: 回收站轮转删除 %s 失败: %v\n", n, err)
		}
		_ = os.Remove(filepath.Join(dir, n+trashMetaSuffix))
	}
}

// trashDirs 列全部回收站分区(恢复时按条目名跨分区找)。
func trashDirs() ([]string, error) {
	roots, err := os.ReadDir(sdk.TrashDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]string, 0, len(roots))
	for _, e := range roots {
		if e.IsDir() {
			out = append(out, filepath.Join(sdk.TrashDir(), e.Name()))
		}
	}
	sort.Strings(out)
	return out, nil
}

func (f *FilesTool) opDelete(ctx context.Context, tool string, a opsArgs) (any, error) {
	if len(a.Paths) == 0 {
		return opErr("file_delete: 需要 paths(字符串数组,可多条)"), nil
	}
	results := make([]any, 0, len(a.Paths))
	failed := 0
	for _, raw := range a.Paths {
		if strings.TrimSpace(raw) == "" {
			results = append(results, map[string]any{"path": raw, "error": "空路径"})
			failed++
			continue
		}
		p, err := f.resolve(ctx, raw, true)
		if err != nil {
			results = append(results, map[string]any{"path": raw, "error": err.Error()})
			failed++
			continue
		}
		if _, err := srcFor(p); err != nil {
			results = append(results, map[string]any{"path": p, "error": err.Error()})
			failed++
			continue
		}
		if a.Permanent {
			if err := sdk.RemoveTree(p); err != nil {
				results = append(results, map[string]any{"path": p, "error": fmt.Sprintf("永久删除失败: %v", err)})
				failed++
				continue
			}
			f.recordRaw(p, "delete", tool, false)
			results = append(results, map[string]any{"path": p, "deleted": "permanent"})
			continue
		}
		entry, abs, err := f.trashPut(ctx, p)
		if err != nil {
			results = append(results, map[string]any{"path": p, "error": fmt.Sprintf("移入回收站失败(**文件仍在原处**): %v", err)})
			failed++
			continue
		}
		f.recordRaw(p, "delete", tool, false)
		results = append(results, map[string]any{"path": p, "deleted": "trash", "entry": entry, "trash_path": abs})
	}
	res := map[string]any{"count": len(results), "permanent": a.Permanent, "results": results}
	if failed > 0 {
		res["failed"] = failed
		res["note"] = "部分条目失败:逐条 error 字段说明了原因,成功的条目已生效"
	} else if !a.Permanent {
		res["note"] = "已移入回收站:用 file_trash_list 查、file_restore 恢复(" +
			fmt.Sprintf("每分区保留最近 %d 份)", trashKeep)
	}
	return res, nil
}

func (f *FilesTool) opTrashList(ctx context.Context, tool string, a opsArgs) (any, error) {
	dirs, err := trashDirs()
	if err != nil {
		return opFail("读回收站", sdk.TrashDir(), err), nil
	}
	if strings.TrimSpace(a.Path) != "" {
		// 指定了路径 = 只看那个目录自己的分区。key 必须**按解析后的路径**算,
		// 不能用当前工作根的 key —— 否则筛选几乎总是空的。
		p, err := f.resolve(ctx, a.Path, false)
		if err != nil {
			return map[string]any{"error": err.Error()}, nil
		}
		dirs = filterTrashDirs(dirs, trashKeyFor(p))
	}
	entries := make([]any, 0, 16)
	var totalBytes int64
	for _, dir := range dirs {
		items, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range items {
			if strings.HasSuffix(e.Name(), trashMetaSuffix) { // 元数据文件本身不是条目
				continue
			}
			abs := filepath.Join(dir, e.Name())
			it := map[string]any{"entry": e.Name(), "trash_path": abs, "project": filepath.Base(dir)}
			var meta trashMeta
			if b, err := os.ReadFile(filepath.Join(dir, e.Name()+trashMetaSuffix)); err == nil {
				if json.Unmarshal(b, &meta) == nil {
					it["original"] = meta.Original
					it["deleted_at"] = meta.DeletedAt.Format(time.RFC3339)
					if meta.SizeKnown {
						it["size"] = meta.Size
						totalBytes += meta.Size
					}
				}
			}
			if fi, err := os.Lstat(abs); err == nil {
				if fi.IsDir() {
					it["type"] = "dir"
				} else {
					it["type"] = "file"
				}
			}
			entries = append(entries, it)
		}
	}
	res := map[string]any{"count": len(entries), "entries": entries, "trash_dir": sdk.TrashDir()}
	if totalBytes > trashMaxBytes {
		res["note"] = fmt.Sprintf("回收站已知大小 %.1f MiB,超过 %d GiB 软上限:请用 file_restore 取回不用的,或直接清理 %s",
			float64(totalBytes)/(1<<20), trashMaxBytes>>30, sdk.TrashDir())
	}
	return res, nil
}

// filterTrashDirs 保留指定分区(分区名精确匹配)。
func filterTrashDirs(dirs []string, key string) []string {
	out := dirs[:0:0]
	for _, d := range dirs {
		if filepath.Base(d) == key {
			out = append(out, d)
		}
	}
	return out
}

func (f *FilesTool) opRestore(ctx context.Context, tool string, a opsArgs) (any, error) {
	if strings.TrimSpace(a.Entry) == "" {
		return opErr("file_restore: 需要 entry(条目名,用 file_trash_list 查)"), nil
	}
	dirs, err := trashDirs()
	if err != nil {
		return opFail("读回收站", sdk.TrashDir(), err), nil
	}
	// 条目名必须是**回收站内的单个名字**:带分隔符/.. 的一律拒。
	// 上一版接受"回收站内的路径"看着方便,实际给了模型一条"用 ../ 拼出任意路径再被移动"
	// 的口子 —— 而这个动作根本不经过沙箱裁决(回收站是工具内部区域)。
	name := strings.TrimSpace(a.Entry)
	if name == "" || name == "." || name == ".." ||
		strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, 0) {
		return opErr("file_restore: entry 只是回收站里的**条目名**(不含路径分隔符):%q;"+
			"条目名见 file_trash_list 的 entry 字段", a.Entry), nil
	}
	var found []string
	for _, dir := range dirs {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			found = append(found, filepath.Join(dir, name))
		}
	}
	switch len(found) {
	case 0:
		return opErr("回收站里没有条目 %q:用 file_trash_list 看现有条目(超龄条目按最近 %d 份轮转淘汰)", name, trashKeep), nil
	case 1:
	default:
		return opErr("回收站里有多个同名条目 %q,无法判断恢复哪一个(同名条目分属不同工作区)", name), nil
	}
	src := found[0]
	dir := filepath.Dir(src)
	meta := trashMeta{}
	if b, err := os.ReadFile(filepath.Join(dir, filepath.Base(src)+trashMetaSuffix)); err == nil {
		_ = json.Unmarshal(b, &meta)
	}
	dst, err := f.restoreTarget(ctx, a, meta)
	if err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	if err := checkDst(dst, a.Overwrite); err != nil {
		return map[string]any{"error": err.Error()}, nil
	}
	cross, err := moveAny(src, dst)
	if err != nil {
		return opFail("恢复", src+" → "+dst, err), nil
	}
	_ = os.Remove(filepath.Join(dir, filepath.Base(src)+trashMetaSuffix))
	f.recordRaw(dst, "restore", tool, true)
	res := map[string]any{"entry": filepath.Base(src), "from": src, "to": dst, "cross_device": cross}
	if meta.Original != "" {
		res["original"] = meta.Original
	}
	return res, nil
}

// restoreTarget 恢复目标:显式 to > 元数据里的原路径(经写裁决);两者都没有 ⇒ 报错(不许瞎猜位置)。
func (f *FilesTool) restoreTarget(ctx context.Context, a opsArgs, meta trashMeta) (string, error) {
	if strings.TrimSpace(a.To) != "" {
		p, err := f.resolve(ctx, a.To, true)
		if err != nil {
			return "", err
		}
		// to 指向已存在的目录 ⇒ 落成 <目录>/<原名>;否则视为目标全路径。
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			base := filepath.Base(meta.Original)
			if base == "" || base == "." || base == string(filepath.Separator) {
				base = "restored"
			}
			return filepath.Join(p, base), nil
		}
		return p, nil
	}
	if strings.TrimSpace(meta.Original) == "" {
		return "", fmt.Errorf("该回收站条目没有原路径记录(元数据缺失):请用 to 指定恢复位置")
	}
	p, err := f.resolve(ctx, meta.Original, true)
	if err != nil {
		return "", err
	}
	if fi, err := os.Stat(filepath.Dir(p)); err != nil {
		return "", fmt.Errorf("原位置的父目录已不在(%s):恢复不了到原处,请用 to 指定新位置", filepath.Dir(p))
	} else if !fi.IsDir() {
		return "", fmt.Errorf("原位置的父路径已变成文件(%s):请用 to 指定新位置", filepath.Dir(p))
	}
	return p, nil
}

// recordRaw 记一条**不含内容差异**的变更(建目录/移动/复制/删除/恢复)。
//
// 为什么不为这类操作读文件内容:一次 200 MB 的复制会把内容读进内存只为生成一条 diff,
// 而 BuildFileChange 对空 before/after 的处理正好就是「无内容差异」—— op 与 path 已经说清发生了什么。
func (f *FilesTool) recordRaw(path, op, tool string, created bool) {
	ev := sdk.BuildFileChange(path, f.relPath(path), op, tool, created, "", "")
	f.emitChange(ev, path)
}
