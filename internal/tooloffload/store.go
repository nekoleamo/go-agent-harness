// store.go:分流原文的**磁盘缓存**(P2-2a)—— 让「已省略」真的能取回来。
//
// 为什么需要它:在此之前,超预算工具结果的原文只活在 Data 里(界面能展开、会话记录里有),
// 但对**模型**而言那份内容就永远消失了 —— 它只能换一种取法重跑一次工具(重跑 `cat 大文件`
// 又是一次同样的读取,还可能因为文件已变而拿到不同内容)。内容寻址落盘之后,模型可以按
// offload_id 逐段取回**当时**那份原文,与用户看到的逐字节一致。
//
// 三条口径:
//   - **内容寻址**:<sha256>.txt。同一份原文重复落盘零成本,也天然幂等(重试安全);
//   - **有界**:单文件上限(默认 8 MiB)+ 保留期(默认 7 天)+ 写入时机会性清理 ——
//     缓存目录在 $GAH_HOME 下随数据根迁移,但**不能无界增长**(那是把磁盘当垃圾桶);
//   - **不静默**:超单文件上限就**不落盘**并把原因交回调用方(提示里如实说"这份太大没缓存"),
//     而不是写一半或悄悄跳过。
package tooloffload

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

const (
	// DefaultMaxBytes 单份原文落盘上限(8 MiB)。
	// 为什么是这个数:`cat 大文件` 的典型失败规模是 10k~2MB;8 MiB 之上的东西落盘也只是
	// 把磁盘撑爆,而模型本来也不该一次吃这么多(真需要就分页读源文件)。
	DefaultMaxBytes = 8 << 20
	// DefaultRetain 缓存保留期(7 天)。够覆盖"这轮翻回去看上一轮的证据",又不至于长期占盘。
	DefaultRetain = 7 * 24 * time.Hour
	// suffix 落盘文件扩展名(纯文本,便于用户直接 grep)。
	suffix = ".txt"
)

// idRe offload_id 形态:sha256 的小写十六进制。**只认这一种** —— id 会进 filepath.Join,
// 任何非十六进制字符都可能是路径穿越的入口。
var idRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// DefaultDir 缓存目录($GAH_HOME/cache/offload)。便携纪律:一切运行数据经数据根派生。
func DefaultDir() string { return filepath.Join(sdk.Home(), "cache", "offload") }

// Store 原文缓存。零值可用(用默认目录/上限/保留期)。
type Store struct {
	// Dir 缓存目录(空 = DefaultDir(),每次现算 —— 运行期 GAH_HOME 变化也跟得上)。
	Dir string
	// MaxBytes 单份原文上限(<=0 = DefaultMaxBytes)。
	MaxBytes int
	// Retain 保留期(<=0 = DefaultRetain)。
	Retain time.Duration
	// Now 时钟(测试注入;nil = time.Now)。
	Now func() time.Time
}

func (s Store) dir() string {
	if s.Dir != "" {
		return s.Dir
	}
	return DefaultDir()
}

func (s Store) maxBytes() int {
	if s.MaxBytes > 0 {
		return s.MaxBytes
	}
	return DefaultMaxBytes
}

func (s Store) retain() time.Duration {
	if s.Retain > 0 {
		return s.Retain
	}
	return DefaultRetain
}

func (s Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// ErrTooLarge 原文超过单文件上限(不落盘;调用方应把原因如实写进给模型的提示)。
var ErrTooLarge = errors.New("原文超过缓存单文件上限,未落盘")

// Save 把原文写入缓存,返回 offload_id(= sha256)。
//
// 超过上限**不落盘**并返回 ErrTooLarge(不写一半、不静默跳过);写盘失败原样返回错误。
// 成功后**同步**清理一次超期文件:目录里通常只有几十份,一次 ReadDir+Stat 是微秒级 ——
// 不上后台 goroutine(那要额外管并发与生命周期,收益不值)。
func (s Store) Save(content string) (string, error) {
	if content == "" {
		return "", errors.New("空内容不需要落盘")
	}
	if len(content) > s.maxBytes() {
		return "", fmt.Errorf("%w:%d 字节 > %d 字节", ErrTooLarge, len(content), s.maxBytes())
	}
	sum := sha256.Sum256([]byte(content))
	id := hex.EncodeToString(sum[:])
	dir := s.dir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, id+suffix)
	if fi, err := os.Stat(dst); err == nil && fi.Size() == int64(len(content)) {
		// 先刷新 mtime 再清理:purgeLocked 按 mtime 判超期,顺序颠倒会先把自己删掉,
		// 随后 Chtimes 静默失败,而 Save 仍返回 id —— 调用方据此告诉模型可以取回,实际已不在。
		now := s.now()
		if err := os.Chtimes(dst, now, now); err != nil {
			return "", fmt.Errorf("刷新缓存 mtime 失败: %w", err)
		}
		s.purgeLocked() // 清理超期文件(本条目刚刷新过,不会被删)
		return id, nil
	}
	tmp, err := os.CreateTemp(dir, ".offload-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	s.purgeLocked()
	return id, nil
}

// Load 读回整份原文。id 形态非法直接拒绝(它是路径的一段)。
func (s Store) Load(id string) (string, error) {
	if !idRe.MatchString(id) {
		return "", fmt.Errorf("offload_id 形态非法(应为 64 位小写十六进制):%q", id)
	}
	raw, err := os.ReadFile(filepath.Join(s.dir(), id+suffix))
	if err != nil {
		return "", fmt.Errorf("取不到缓存原文(可能已超期清理,或来自别的实例):%w", err)
	}
	return string(raw), nil
}

// Page 一页取回结果。
type Page struct {
	Content    string `json:"content"`
	Offset     int    `json:"offset"`      // 本页起始(rune 下标)
	Limit      int    `json:"limit"`       // 调用方要求的长度(rune)
	Total      int    `json:"total"`       // 原文总长(rune)
	NextOffset int    `json:"next_offset"` // 下一页起点(0 = 没有下一页)
	More       bool   `json:"more"`        // 是否还有下一页
	Bytes      int    `json:"bytes"`       // 本页字节数(便于核对总量)
	FileBytes  int    `json:"file_bytes"`  // 原文总字节数
}

// Page 按 rune 分页取回(offset/limit 都以字符计,避免把多字节字符切开导致拼不回原样)。
// limit<=0 用默认 4000 字符;offset 越界返回空页(more=false),不报错 —— 那是"已经到底"。
func (s Store) Page(id string, offset, limit int) (Page, error) {
	text, err := s.Load(id)
	if err != nil {
		return Page{}, err
	}
	r := []rune(text)
	if limit <= 0 {
		limit = 4000
	}
	if offset < 0 {
		offset = 0
	}
	if offset > len(r) {
		offset = len(r)
	}
	end := offset + limit
	if end > len(r) {
		end = len(r)
	}
	seg := string(r[offset:end])
	more := end < len(r)
	next := 0
	if more {
		next = end
	}
	return Page{
		Content: seg, Offset: offset, Limit: limit, Total: len(r),
		NextOffset: next, More: more, Bytes: len(seg), FileBytes: len(text),
	}, nil
}

// Purge 清理超期文件,返回删除个数。
func (s Store) Purge() (int, error) { return s.purgeLocked() }

// purgeLocked 机会性清理(调用方不必在意错误:清理失败不该让主路径失败)。
func (s Store) purgeLocked() (int, error) {
	dir := s.dir()
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	cutoff := s.now().Add(-s.retain())
	removed := 0
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		// 临时文件(写一半崩了留下的)一并清:它们永远不会被读。
		if strings.HasPrefix(name, ".offload-") {
			if fi, err := e.Info(); err == nil && fi.ModTime().Before(cutoff) {
				if os.Remove(filepath.Join(dir, name)) == nil {
					removed++
				}
			}
			continue
		}
		if !strings.HasSuffix(name, suffix) {
			continue
		}
		fi, err := e.Info()
		if err != nil || !fi.ModTime().Before(cutoff) {
			continue
		}
		if os.Remove(filepath.Join(dir, name)) == nil {
			removed++
		}
	}
	return removed, nil
}

// List 当前缓存条目(按修改时间升序;诊断/测试用)。
func (s Store) List() []string {
	ents, err := os.ReadDir(s.dir())
	if err != nil {
		return nil
	}
	type item struct {
		name string
		mod  time.Time
	}
	var items []item
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), suffix) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		items = append(items, item{name: e.Name(), mod: fi.ModTime()})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].mod.Before(items[j].mod) })
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, strings.TrimSuffix(it.name, suffix))
	}
	return out
}

// —— 给模型的取回线索(P2-2a) ——
//
// 为什么把 id 写进**瘦身后的内容**而不是系统提示:只有这里知道"是哪一条结果被裁了";
// 写进系统提示会变成每轮都付的常数成本(与 hint 常量同一理由)。

// pageHint 拿到 offload_id 之后的行动指引。
const pageHint = "要读被省略的原文:tool_result_page(offload_id, offset, limit) 分段取回(与界面看到的逐字节一致)"

// Annotate 把 offload_id 与取回方式补进瘦身内容:
//   - JSON 形态:写进已有 `_offloaded` 对象(模型读结论字段时顺带看见);
//   - 信封形态(纯文本):末尾追加一行。
func Annotate(visible, id string) string {
	if id == "" {
		return visible
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(visible), &obj); err == nil {
		info, _ := obj["_offloaded"].(map[string]any)
		if info == nil {
			info = map[string]any{}
		}
		info["offload_id"] = id
		info["page_hint"] = pageHint
		obj["_offloaded"] = info
		if b, err := json.Marshal(obj); err == nil {
			return string(b)
		}
	}
	return visible + "\noffload_id=" + id + " —— " + pageHint
}

// MarkUncached 原文因超上限没落盘时,把这件事如实写进内容(不假装可以取回)。
func MarkUncached(visible, reason string) string {
	if reason == "" {
		return visible
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(visible), &obj); err == nil {
		info, _ := obj["_offloaded"].(map[string]any)
		if info == nil {
			info = map[string]any{}
		}
		info["cache_note"] = reason
		obj["_offloaded"] = info
		if b, err := json.Marshal(obj); err == nil {
			return string(b)
		}
	}
	return visible + "\n(cache_note: " + reason + ")"
}
