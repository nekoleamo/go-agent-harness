// 本文件:F1 文件操作工具(M1)——列举/通配/内容搜索/建目录/移动/复制/重命名/删除(回收站)/恢复。
//
// 三条贯穿全文件的硬纪律:
//
//  1. **写目标一律经 resolve(ctx, …, true)**(与 file_write 同一条裁决链):漏一个就是越界写。
//     读动作经 resolve(…, false);回收站路径是工具内部派生,**不经**裁决(它不是用户给的写目标)。
//  2. **跨卷必须 copy+delete,不能只 rename**(D3):`/sdcard` → `$GAH_HOME`、macOS 外置卷、
//     Windows 跨盘都会让 os.Rename 报 EXDEV。失败时先 rename,失败再 copy+fsync+校验大小+删源,
//     copy 失败**保留源文件**(绝不两头都没)。
//  3. **默认不覆盖**:dst 已存在 ⇒ 报错;`overwrite: true` 才覆盖(D2)。
//     写路径一律「同目录临时文件 + rename」落盘(原子),失败清理临时文件,不留半截。
package toolfiles

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/nekoleamo/go-agent-harness/sdk"
	"strconv"
	"strings"
)

// 上限与默认值(D2 定稿):超限**如实说**(还有更多/请收窄),不静默截断。
const (
	listDefaultLimit = 200
	listMaxLimit     = 1000
	globDefaultLimit = 1000
	globMaxLimit     = 5000
	grepDefaultLimit = 100
	grepMaxLimit     = 500
	// grepMaxLine 单行最长返回字符数(超长行截断并标 …):一行几 MB 的 minified 文件会撑爆上下文。
	grepMaxLine = 500
	// grepSkipFileSize 单文件超过此大小直接跳过(二进制/大日志);跳过的数量如实报出。
	grepSkipFileSize = 2 << 20
	// trashKeep / trashMaxBytes 回收站保留份数与总量上限(对齐 roles/skills 的 maxTrashKeep=20)。
	trashKeep = 20
	// trashMetaSuffix 回收站条目的元数据文件后缀(条目名 + 它 = 原路径/删除时间)。
	trashMetaSuffix = ".meta.json"
	trashMaxBytes   = 2 << 30
)

// opsNames F1 新增动作清单(注册与分派共用一份,避免两处漂移)。
var opsNames = []string{
	"file_list", "file_glob", "file_grep", "file_mkdir",
	"file_move", "file_copy", "file_rename", "file_delete",
	"file_trash_list", "file_restore",
}

// isOpsTool 该名是否属于 F1 新增动作(与之相对的是 file_read/write/append/edit 四件套)。
func isOpsTool(name string) bool {
	for _, n := range opsNames {
		if n == name {
			return true
		}
	}
	return false
}

// opsArgs F1 动作的统一入参(各动作只取自己那几个字段)。
// 分开解析而非各写各的:少一次 json.Unmarshal 的样板,字段口径也只有一处。
type opsArgs struct {
	Path       string   `json:"path,omitempty"`
	From       string   `json:"from,omitempty"`
	To         string   `json:"to,omitempty"`
	Name       string   `json:"name,omitempty"`
	Paths      []string `json:"paths,omitempty"`
	Pattern    string   `json:"pattern,omitempty"`
	Glob       string   `json:"glob,omitempty"`
	Limit      int      `json:"limit,omitempty"`
	Cursor     string   `json:"cursor,omitempty"`
	Entry      string   `json:"entry,omitempty"`
	IgnoreCase bool     `json:"ignore_case,omitempty"`
	Overwrite  bool     `json:"overwrite,omitempty"`
	Permanent  bool     `json:"permanent,omitempty"`
	// Parents *bool 三态:nil = 缺省(连父目录一起建),false = 只建自己(父目录不存在则报错)。
	Parents *bool `json:"parents,omitempty"`
}

// opsSchema 各动作的入参 schema。
func opsSchema(name string) map[string]any {
	str := map[string]any{"type": "string"}
	boolean := map[string]any{"type": "boolean"}
	num := map[string]any{"type": "integer"}
	obj := func(required []any, props map[string]any) map[string]any {
		return map[string]any{"type": "object", "required": required, "properties": props}
	}
	switch name {
	case "file_list":
		return obj([]any{"path"}, map[string]any{
			"path": str, "limit": num, "cursor": str})
	case "file_glob":
		return obj([]any{"path", "pattern"}, map[string]any{
			"path": str, "pattern": str, "limit": num})
	case "file_grep":
		return obj([]any{"path", "pattern"}, map[string]any{
			"path": str, "pattern": str, "glob": str, "ignore_case": boolean, "limit": num})
	case "file_mkdir":
		return obj([]any{"path"}, map[string]any{"path": str, "parents": boolean}) // 缺省=连父目录一起建
	case "file_move", "file_copy":
		return obj([]any{"from", "to"}, map[string]any{
			"from": str, "to": str, "overwrite": boolean})
	case "file_rename":
		return obj([]any{"path", "name"}, map[string]any{
			"path": str, "name": str, "overwrite": boolean})
	case "file_delete":
		return obj([]any{"paths"}, map[string]any{
			"paths": map[string]any{"type": "array", "items": str}, "permanent": boolean})
	case "file_trash_list":
		return obj(nil, map[string]any{"path": str})
	case "file_restore":
		return obj([]any{"entry"}, map[string]any{
			"entry": str, "to": str, "overwrite": boolean})
	}
	return obj(nil, map[string]any{})
}

// opsDesc 工具描述。**上限与破坏性语义必须写在描述里**(D2:模型据此决定下一步),
// 尤其是「默认不覆盖」与「删除进回收站可恢复」——这两条错了就是用户丢文件。
func opsDesc(name string) string {
	switch name {
	case "file_list":
		return "列目录内容:{path}(目录必填),返回 name/type/size/mod_time。" +
			fmt.Sprintf("默认 %d 条/页,limit ≤ %d,cursor 续页;截断时返回 next_cursor。", listDefaultLimit, listMaxLimit)
	case "file_glob":
		return "按通配符递归找文件:{path=根目录, pattern=如 **/*.go 或 *.md}。" +
			fmt.Sprintf("默认最多 %d 条;想收窄就换 pattern。", globDefaultLimit)
	case "file_grep":
		return "在目录里搜文件内容(Go 正则):{path, pattern},可选 glob(只搜匹配文件)、ignore_case、limit。" +
			fmt.Sprintf("默认 %d 条命中,单行截断到 %d 字符,大于 %d KiB 的文件会跳过(跳过数量在结果里报)。",
				grepDefaultLimit, grepMaxLine, grepSkipFileSize>>10)
	case "file_mkdir":
		return "建目录:{path};缺省会连父目录一起建,parents=false 只建自己(父目录不存在会报错)。目录已存在会报错。"
	case "file_move":
		return "移动文件/目录:{from, to}。**默认不覆盖**:to 已存在会报错,确实要覆盖才传 overwrite: true。" +
			"跨设备(如 /sdcard → 数据根)自动改用复制+删除,不会丢文件。"
	case "file_copy":
		return "复制文件/目录:{from, to}。**默认不覆盖**:to 已存在会报错,确实要覆盖才传 overwrite: true。"
	case "file_rename":
		return "重命名(只改名字,同目录内):{path, name}。name 只能是单个文件名,不能带路径分隔符。" +
			"**默认不覆盖**:同名已存在会报错。"
	case "file_delete":
		return "删除文件/目录:{paths}(字符串数组)。默认移入回收站(可用 file_trash_list 查、file_restore 恢复);" +
			"permanent: true 才是真删,不可恢复 —— 除非用户明确要求,否则别用。"
	case "file_trash_list":
		return "列回收站条目:{path 可选=只列某个工作区目录的条目};返回原路径/删除时间/大小。" +
			"删除文件后想找回,先看这里。"
	case "file_restore":
		return "从回收站恢复:{entry=条目名};默认恢复到删除时的原路径,to 可指定别处(目录需已存在)。" +
			"目标已存在会报错,确实要覆盖才传 overwrite: true。"
	}
	return name
}

// opsPathParams 路径参数能力声明(宿主 pre-execute 路径沙箱据此裁决;**声明优先**,不许绕开)。
// 读写分开声明:移动/复制的源是读、目标是写 —— 只声明写目标会让源侧少一次裁决。
func opsPathParams(name string) []sdk.PathParam {
	switch name {
	case "file_list", "file_glob", "file_grep":
		return []sdk.PathParam{{Arg: "path", Access: sdk.PathRead, Optional: true}}
	case "file_mkdir":
		return []sdk.PathParam{{Arg: "path", Access: sdk.PathWrite}}
	case "file_move", "file_copy":
		return []sdk.PathParam{{Arg: "from", Access: sdk.PathRead}, {Arg: "to", Access: sdk.PathWrite}}
	case "file_rename":
		return []sdk.PathParam{{Arg: "path", Access: sdk.PathWrite}, {Arg: "name", Access: sdk.PathRead, Optional: true}}
	case "file_delete":
		return []sdk.PathParam{{Arg: "paths", Access: sdk.PathWrite, Many: true}}
	case "file_trash_list":
		return []sdk.PathParam{{Arg: "path", Access: sdk.PathRead, Optional: true}}
	case "file_restore":
		return []sdk.PathParam{{Arg: "to", Access: sdk.PathWrite, Optional: true}}
	}
	return nil
}

// ── 分发与入参校验 ────────────────────────────────────────────────

// execOps F1 动作统一分发。错误一律以 {"error": …} 返回(与四件套同口径):
// 模型看得见文案才改得了下一步,工具层不该把「目标已存在」变成一次内部异常。
func (f *FilesTool) execOps(ctx context.Context, name, raw string) (any, error) {
	var a opsArgs
	if strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &a); err != nil {
			return opErr("%s: args: %v", name, err), nil
		}
	}
	switch name {
	case "file_list":
		return f.opList(ctx, name, a)
	case "file_glob":
		return f.opGlob(ctx, name, a)
	case "file_grep":
		return f.opGrep(ctx, name, a)
	case "file_mkdir":
		return f.opMkdir(ctx, name, a)
	case "file_move":
		return f.opMove(ctx, name, a)
	case "file_copy":
		return f.opCopy(ctx, name, a)
	case "file_rename":
		return f.opRename(ctx, name, a)
	case "file_delete":
		return f.opDelete(ctx, name, a)
	case "file_trash_list":
		return f.opTrashList(ctx, name, a)
	case "file_restore":
		return f.opRestore(ctx, name, a)
	}
	return opErr("未知文件操作 %s", name), nil
}

// opErr 统一错误出口(与四件套的 map[string]any{"error": …} 同形)。
func opErr(format string, args ...any) map[string]any {
	return map[string]any{"error": fmt.Sprintf(format, args...)}
}

// opFail 动作失败出口:补上「为什么」与可行动的出路。
func opFail(action, p string, err error) map[string]any {
	return map[string]any{"error": fmt.Sprintf("%s %s: %v", action, p, err)}
}

// parseLimit 取页长:0/缺省 → 默认;超上限 → 夹到上限(并在结果里如实说明,见 note)。
func parseLimit(v, def, max int) int {
	if v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}

// parseCursor 游标 = 已列出的条目数(目录读取按文件名排序,顺序稳定)。
func parseCursor(s string, total int) (int, error) {
	if strings.TrimSpace(s) == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("cursor 只能是 0..%d 的整数,得 %q", total, s)
	}
	if n > total {
		return 0, fmt.Errorf("cursor=%d 越界(当前共 %d 条,用 0 重新开始)", n, total)
	}
	return n, nil
}
