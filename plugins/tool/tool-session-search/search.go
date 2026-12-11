// 跨会话检索(S-P2-5):查**内嵌记忆索引**,不扫 jsonl(P4-4e)。
//
// 数据源与写法:
//   - 事件库 = $GAH_HOME/memory/mnemo.db(internal/memostore 写时直通,见 host-session-log);
//   - 会话目录里的 workspaces.json / meta.json 仍读,但只用来**补显示信息**
//     (显示名 / 概述 / key→真实目录),不参与检索;
//   - 检索走内嵌引擎的 base 档(纯词法:fts 英文 + cjk bigram 中文,零模型),
//     由 internal/memostore.Query 按 scope 收窄到当前项目。
//
// 为什么换掉线性扫描:旧实现对每个会话逐行读 + 逐词比对,成本 = O(库大小),
// 于是必须靠"文件数/字节/事件/时限"四道预算兜底,结果里动不动就 truncated=true
// —— 而 truncated 一旦常态出现,"没搜到"与"没扫到"就再也分不清。索引查询把成本
// 压成"与库大小基本无关",truncated 恒为 false(这条有验收用例钉着)。
//
// 命中仍是历史记录、不是当前事实;输出带会话文件/时间,由模型自己判断是否仍成立。
package toolsessionsearch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nekoleamo/go-agent-harness/internal/memostore"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// Scope 检索范围。
type Scope string

const (
	// ScopeWorkspace 只在当前工作区的会话里检索(默认;跨项目内容不进模型上下文)。
	ScopeWorkspace Scope = "workspace"
	// ScopeAll 全部工作区(需调用方显式选择)。
	ScopeAll Scope = "all"
)

// 检索预算:内嵌引擎的查询成本与库大小基本无关(索引查询),这里只留一个上限防滥用。
const (
	// queryTimeout 单次检索的上限(异常情况下不让工具悬挂)。
	queryTimeout = 5 * time.Second
)

// 输出粒度上限。
const (
	previewRunes = 160 // 会话首条用户消息省略版长度
)

// Options 检索参数。
type Options struct {
	Root      string        // 会话目录(空 = $GAH_HOME/sessions;只用于读 meta.json/workspaces.json)
	Query     string        // 查询词(空白分隔;空 = 最近会话模式)
	Limit     int           // 返回条数(0 = 默认 5;上限 maxLimit)
	Scope     Scope         // "" = workspace
	Workspace string        // 当前工作区绝对路径(空 = os.Getwd())
	Timeout   time.Duration // 单次检索上限(0 = queryTimeout)
}

// Match 一条命中片段(同一事件多个字段命中只出一条,取最相关字段做片段)。
type Match struct {
	Kind  string   `json:"kind"`         // 事件类型(如 user/message)
	Role  string   `json:"role"`         // user|assistant|tool
	Seq   uint64   `json:"seq"`          // 会话内事件序号
	TS    string   `json:"ts,omitempty"` // 事件时间(RFC3339)
	Terms []string `json:"terms"`        // 该片段命中的查询词
	Text  string   `json:"text"`         // 命中点上下文片段(压平换行)
	Score float64  `json:"score"`
}

// Hit 一个会话的检索结果。
type Hit struct {
	File    string   `json:"session_file"` // 文件名(会话落盘名,可据此回溯)
	ID      string   `json:"session_id"`   // 会话 id(空 = 主会话 <key>.jsonl)
	Name    string   `json:"name,omitempty"`
	Dir     string   `json:"dir"` // 项目真实目录(key 反查 workspaces.json;未知 = 空)
	Key     string   `json:"project_key"`
	Preview string   `json:"preview,omitempty"` // 首条用户消息省略版
	Summary string   `json:"summary,omitempty"` // F3 概述(meta.json 缓存;无 = 空)
	Topics  []string `json:"topics,omitempty"`
	Frames  int      `json:"frames"` // 事件条数
	MTime   int64    `json:"mtime"`  // 文件修改时间(unix 秒)
	LastTS  string   `json:"last_ts,omitempty"`
	Score   float64  `json:"score"` // 会话总分 = Σ 全部命中事件的分数(片段只保留前 maxMatchesPerSession 条)
	Matches []Match  `json:"matches,omitempty"`
}

// Result 检索结果。
type Result struct {
	Mode      string   `json:"mode"` // match(有查询词)| recent(空查询 = 最近会话)
	Query     string   `json:"query,omitempty"`
	Scope     string   `json:"scope"`
	Workspace string   `json:"workspace"`
	Sessions  int      `json:"sessions_scanned"` // 参与扫描的会话文件数
	Events    int      `json:"events_scanned"`
	Bytes     int64    `json:"bytes_scanned"`
	Truncated bool     `json:"truncated"` // 预算用尽 → 结果可能不完整(必须让调用方看见)
	Notes     []string `json:"notes,omitempty"`
	Hits      []Hit    `json:"hits"`
}

// Search 执行检索。返回 error 仅限参数非法;数据缺失/为空以 Notes 显式说明(不静默)。
func Search(opt Options) (Result, error) {
	if opt.Scope == "" {
		opt.Scope = ScopeWorkspace
	}
	if opt.Scope != ScopeWorkspace && opt.Scope != ScopeAll {
		return Result{}, fmt.Errorf("scope 只能是 workspace|all,收到 %q", opt.Scope)
	}
	if opt.Limit <= 0 {
		opt.Limit = defaultLimit
	}
	if opt.Limit > maxLimit {
		opt.Limit = maxLimit
	}
	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = queryTimeout
	}

	root := opt.Root
	if root == "" {
		root = filepath.Join(sdk.Home(), "sessions")
	}
	ws := opt.Workspace
	if ws == "" {
		if wd, err := os.Getwd(); err == nil {
			ws = wd
		}
	}
	res := Result{Scope: string(opt.Scope), Workspace: ws, Query: opt.Query, Hits: []Hit{}}
	res.Mode = "match"
	if strings.TrimSpace(opt.Query) == "" {
		res.Mode = "recent"
	}

	keys, dirs := loadWorkspaces(root)
	curKey := currentKey(ws, keys, dirs)
	if opt.Scope == ScopeAll {
		curKey = "" // 跨项目:不收窄
	}

	st, err := memostore.OpenRead()
	if err != nil {
		// 库还没建立(例如全新数据根、且这次启动还没写任何会话):显式说明,
		// 并告知历史会话会在启动时导入 —— 不假装"没有命中"。
		res.Notes = append(res.Notes, "记忆库尚未建立(还没有会话写入,或历史导入尚未开始);稍后再试")
		return res, nil
	}
	defer st.Close()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	hits, err := st.Query(ctx, opt.Query, opt.Limit, curKey)
	if err != nil {
		res.Notes = append(res.Notes, "检索失败(记忆库不可读): "+err.Error())
		return res, nil
	}
	names, metas := loadIndexes(root)
	ids := make([]string, 0, len(hits))
	for _, h := range hits {
		ids = append(ids, h.SessionID)
	}
	frames, _ := st.Frames(ids) // 事件条数只是显示信息:取不到就不显示(不因此报错)

	for _, h := range hits {
		key := h.Project
		file := h.SessionID + ".jsonl"
		hit := Hit{
			File:    file,
			ID:      sessionIDOf(h.SessionID, key),
			Name:    names[file],
			Key:     key,
			Dir:     dirs[key],
			Preview: clipRunes(mnemoTitle(h.Title), previewRunes),
			Summary: metaSummary(metas[file]),
			Topics:  metaTopics(metas[file]),
			Frames:  frames[h.SessionID],
			MTime:   h.StartedAt / 1000,
			Score:   h.Score,
		}
		if h.Event.Text != "" {
			hit.Matches = []Match{{
				Kind:  h.Event.Kind,
				Role:  h.Event.Role,
				Seq:   uint64(h.Event.TurnIdx),
				Text:  flatten(h.Event.Text),
				Score: h.Score,
			}}
		}
		res.Hits = append(res.Hits, hit)
	}
	res.Sessions = len(res.Hits)
	if res.Mode == "recent" {
		res.Sessions = len(res.Hits)
	}
	if len(res.Hits) == 0 {
		res.Notes = append(res.Notes, noHitNote(opt.Scope, ws, opt.Query))
	}
	return res, nil
}

// sessionIDOf 会话文件名 → 会话 id:<key>.jsonl = 主会话(空);
// <key>-<ts>-<n>.jsonl / <key>.<id>.jsonl = 子会话(id 是去掉 key 与分隔符的余下部分)。
func sessionIDOf(sid, key string) string {
	if key != "" && strings.HasPrefix(sid, key) {
		rest := strings.TrimPrefix(sid[len(key):], ".")
		rest = strings.TrimPrefix(rest, "-")
		return rest
	}
	return ""
}

// noHitNote 没命中时的说明:区分"这个工作区还没有会话"与"这个问句确实没搜到"。
func noHitNote(scope Scope, ws, query string) string {
	if strings.TrimSpace(query) == "" {
		if scope == ScopeWorkspace {
			return "当前工作区还没有会话记录: " + ws
		}
		return "还没有任何会话记录"
	}
	return "没有命中(检索的是会话事件索引;换个更具体的词试试)"
}

// metaSummary / metaTopics meta.json 里的概述(可能没有 = 空)。
func metaSummary(m sessionMeta) string {
	if m.Summary == nil {
		return ""
	}
	return m.Summary.Text
}

func metaTopics(m sessionMeta) []string {
	if m.Summary == nil {
		return nil
	}
	return m.Summary.Topics
}

// flatten 片段压成单行(输出是给模型读的,换行会被当成段落结构)。
func flatten(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// mnemoTitle 会话标题来自首条用户消息,可能带换行。
func mnemoTitle(t string) string {
	return strings.TrimSpace(strings.SplitN(t, "\n", 2)[0])
}

// Search 执行检索。返回 error 仅限参数非法;数据缺失/为空以 Notes 显式说明(不静默)。
type sessionMeta struct {
	Name    string `json:"name,omitempty"`
	Summary *struct {
		Text   string   `json:"text"`
		Topics []string `json:"topics,omitempty"`
	} `json:"summary,omitempty"`
}

func currentKey(dir string, keys []string, dirs map[string]string) string {
	if dir != "" {
		for _, k := range keys {
			if sameDir(dirs[k], dir) {
				return k
			}
		}
	}
	return sdk.ProjectKey(dir)
}

func sameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, ea := filepath.EvalSymlinks(filepath.Clean(a))
	rb, eb := filepath.EvalSymlinks(filepath.Clean(b))
	return ea == nil && eb == nil && ra == rb
}

func loadWorkspaces(root string) (keys []string, dirs map[string]string) {
	dirs = map[string]string{}
	b, err := os.ReadFile(filepath.Join(root, "workspaces.json"))
	if err != nil {
		return nil, dirs
	}
	var recs []sdk.ProjectInfo
	if err := json.Unmarshal(b, &recs); err != nil {
		return nil, dirs
	}
	for _, r := range recs {
		if r.Key == "" {
			continue
		}
		keys = append(keys, r.Key)
		dirs[r.Key] = r.Dir
	}
	return keys, dirs
}

func loadIndexes(root string) (map[string]string, map[string]sessionMeta) {
	names := map[string]string{}
	metas := map[string]sessionMeta{}
	if b, err := os.ReadFile(filepath.Join(root, "meta.json")); err == nil {
		var m map[string]sessionMeta
		if json.Unmarshal(b, &m) == nil {
			for k, v := range m {
				metas[k] = v
				if v.Name != "" {
					names[k] = v.Name
				}
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(root, "names.json")); err == nil {
		var m map[string]string
		if json.Unmarshal(b, &m) == nil {
			for k, v := range m {
				if _, ok := names[k]; !ok && v != "" {
					names[k] = v
				}
			}
		}
	}
	return names, metas
}

func clipRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
