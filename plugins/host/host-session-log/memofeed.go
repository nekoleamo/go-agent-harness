// memofeed.go:会话落盘 → 记忆库的**写时直通**(P4-4c)与首启导入(4g)。
//
// 三条不可让的边界:
//  1. 主线只写 jsonl。记忆库走有界队列 + 后台批量(internal/memostore.Writer),
//     `Append` 里只做一次内存入队,任何失败都只记告警 —— 记忆库挂了不能把会话写坏;
//  2. 一行 jsonl 就是一条事实。喂给记忆库的正是**刚落盘的那一行字节**(不是重新序列化
//     的对象),所以"搜到的文本"与"文件里的文本"永远同源;
//  3. 首启导入是**后台一次性**的,且在锁外进行:启动时不解析 18 MiB 历史(那会让
//     冷启动变慢),早到的检索命令会先看到"部分已导入"(它本来就只承诺"搜到已有的")。
package sessionlog

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nekoleamo/mnemo/mnemoapi"

	"github.com/nekoleamo/go-agent-harness/internal/memostore"
	"github.com/nekoleamo/go-agent-harness/sdk"
)

// memofeed 一个 ctx 一份(多会话并行写同一个库,共用同一个写入器)。
type memofeed struct {
	mu   sync.Mutex
	st   *memostore.Store
	w    *memostore.Writer
	warn func(string)
	// sessionMeta 每个会话文件只登记一次元信息(标题/项目/开始时间) —— 每行都写一遍
	// 会让 upsert 变成写放大。
	sessionMeta map[string]bool
	keys        []string // workspaces.json 里的项目 key(最长优先)
	backfill    sync.Once
	backfillWG  sync.WaitGroup // 后台首启导入(Close 要等它,否则关库时它还在查询)
	closing     bool           // Close 已开始:新 feed 不再入队,但允许已起的导入跑完
	closed      bool
}

// newMemofeed 构造(home 为空 = 不启用;调用方据 GAH_HOME 判定)。
func newMemofeed(warn func(string)) *memofeed {
	return &memofeed{
		warn:        warn,
		sessionMeta: map[string]bool{},
	}
}

// enabled 是否已启用(库打不开时保持 false,不影响会话落盘)。
func (m *memofeed) enabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.w != nil && !m.closed && !m.closing
}

// open 懒加载打开库 + 起写入器。失败只告警一次并永久停用(不重试打日志刷屏)。
func (m *memofeed) open() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.w != nil || m.closed {
		return m.w != nil
	}
	st, err := memostore.Open()
	if err != nil {
		m.closed = true
		m.warnOnce("记忆库打开失败(会话检索将不可用): " + err.Error())
		return false
	}
	if err := st.EnsureSource(memostore.SourceID, sessionsDir()); err != nil {
		m.warnOnce("记忆库来源登记失败: " + err.Error())
	}
	m.mu.Unlock()
	m.loadKeys(sessionsDir())
	m.mu.Lock()
	if m.closed {
		// 真关完了(不是 closing):Close 已经走过"取 w/st → 关"的那一步,看不到这个新库 ——
		// 必须自己关掉,否则句柄泄漏(Windows 上表现成 TempDir 删不掉 mnemo.db)。
		// closing 期间**允许**开:Close 正等着后台导入跑完,随后会把这里的 w/st 一起关掉。
		_ = st.Close()
		return false
	}
	m.st = st
	m.w = memostore.NewWriter(st, func(err error) {
		m.warnOnce("记忆库写入失败(会话不受影响): " + err.Error())
	})
	return true
}

func (m *memofeed) warnOnce(msg string) {
	if m.warn != nil {
		m.warn(msg)
	}
}

// feed 把刚落盘的一行喂进记忆库(sessionPath 是那个 jsonl 的绝对路径)。
func (m *memofeed) feed(sessionPath string, line []byte) {
	if sessionPath == "" || len(line) == 0 {
		return
	}
	m.mu.Lock()
	closing := m.closing || m.closed
	m.mu.Unlock()
	if closing {
		return // 正在卸载:不再开库/入队(否则会与 Close 抢着建库)
	}
	if !m.open() {
		return
	}
	sid := strings.TrimSuffix(filepath.Base(sessionPath), ".jsonl")
	m.mu.Lock()
	first := !m.sessionMeta[sid]
	if first {
		m.sessionMeta[sid] = true
	}
	w := m.w
	m.mu.Unlock()
	if first {
		w.Session(sessionRow(sid, m.projectKeyOf(sid), sessionPath, line))
	}
	if row, ok := memostore.EventFromJSON(sid, line); ok {
		w.Append(row)
	}
}

// sessionRow 会话元信息:项目键取自文件名(与 host-cwd-sessions 同口径),
// 标题取这次的第一条用户消息(拿不到就留空,等首启导入补)。
func sessionRow(sid, project, path string, line []byte) mnemoapi.SessionRow {
	start := time.Now().UnixMilli()
	if fi, err := os.Stat(path); err == nil {
		start = fi.ModTime().UnixMilli()
	}
	return mnemoapi.SessionRow{
		ID:        sid,
		SourceID:  memostore.SourceID,
		Harness:   "gah",
		Project:   project,
		Title:     memostore.SessionTitle(line),
		StartedAt: start,
	}
}

// backfillOnce 首启导入已有会话(幂等:游标在库里,二次启动只补增量)。
func (m *memofeed) backfillOnce(root string) {
	if root == "" {
		return
	}
	// 先同步看一眼"有没有历史会话":没有就当**不存在这件事** —— 不打开库、不建目录。
	// 这条不只是省事:全新数据根(或测试里的临时根)不该因为一次启动就多出一个空库。
	if !hasSessionFiles(root) {
		return
	}
	m.backfill.Do(func() {
		// Add 与 Close 的 Wait 要序列化：在 m.mu 内先看 closing/closed 再 Add，
		// 避免 Close 先进入 Wait 而这里才 Add（Add-after-Wait 误用会 panic）。
		m.mu.Lock()
		if m.closing || m.closed {
			m.mu.Unlock()
			return
		}
		m.backfillWG.Add(1)
		m.mu.Unlock()
		go func() {
			defer m.backfillWG.Done()
			if !m.open() {
				return
			}
			m.mu.Lock()
			if m.closed { // 插件已在导入过程中被卸载:不再动库
				m.mu.Unlock()
				return
			}
			st, w := m.st, m.w
			m.mu.Unlock()
			res, err := memostore.ImportSessions(st, w, root)
			if err != nil {
				m.warnOnce("会话历史导入失败(已导入的部分仍可检索): " + err.Error())
				return
			}
			w.Flush()
			if res.Events > 0 {
				m.warnOnce("已导入会话历史: " + strconv.Itoa(res.Files) + " 个文件 / " + strconv.Itoa(res.Events) + " 条事件")
			}
		}()
	})
}

// hasSessionFiles 会话目录里是否有 .jsonl(不递归、不解析)。
func hasSessionFiles(root string) bool {
	entries, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			return true
		}
	}
	return false
}

// Close 停写入器并关库(落完剩余队列)。
func (m *memofeed) Close() {
	m.mu.Lock()
	if m.closed || m.closing {
		m.mu.Unlock()
		return
	}
	// 先置 closing(新 feed 就此停手),再等后台首启导入跑完,最后才关库(2026-12-13 CI 实测):
	// 不等的话它可能在 ImportSessions 里跑查询时库就被关了 —— Windows 上文件句柄要等那条
	// 查询结束才释放,TempDir 清理直接红(unlinkat: The process cannot access the file);
	// POSIX 删得掉,所以本机看不出来。也不能先置 closed:那样后台导入会看到"已关闭"直接放弃,
	// 库都不建(本地的 TestMemofeedBackfill 就是这么逮到的)。
	m.closing = true
	m.mu.Unlock()
	m.backfillWG.Wait()
	m.mu.Lock()
	m.closed = true
	w, st := m.w, m.st
	m.w, m.st = nil, nil
	m.mu.Unlock()
	if w != nil {
		_ = w.Close()
	}
	if st != nil {
		_ = st.Close()
	}
}

// projectKeyOf 会话文件名里的项目键(与导入侧同一口径:workspaces.json 的最长 key 前缀)。
// keys 在每个 ctx 里缓存一次:它只在会话登记时用,而 workspaces.json 的变化由
// host-cwd-sessions 负责(新工作区要等下次登记才会出现新 key,不影响已登记会话)。
func (m *memofeed) projectKeyOf(sid string) string {
	m.mu.Lock()
	keys := m.keys
	m.mu.Unlock()
	return memostore.ProjectOfSession(sid, keys)
}

// loadKeys 读一次 workspaces.json 的 key 表(失败 = 空表,归属退回整段)。
func (m *memofeed) loadKeys(root string) {
	keys := memostore.WorkspaceKeys(root)
	m.mu.Lock()
	m.keys = keys
	m.mu.Unlock()
}

// 会话目录(与 host-cwd-sessions 一致:GAH_HOME/sessions)。
func sessionsDir() string { return filepath.Join(sdk.Home(), "sessions") }
