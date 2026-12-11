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
	backfill    sync.Once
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
	return m.w != nil && !m.closed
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
	if err := st.EnsureSource(memostore.SourceID, memostore.Dir()); err != nil {
		m.warnOnce("记忆库来源登记失败: " + err.Error())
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
		w.Session(sessionRow(sid, sessionPath, line))
	}
	if row, ok := memostore.EventFromJSON(sid, line); ok {
		w.Append(row)
	}
}

// sessionRow 会话元信息:项目键取自文件名(与 host-cwd-sessions 同口径),
// 标题取这次的第一条用户消息(拿不到就留空,等首启导入补)。
func sessionRow(sid, path string, line []byte) mnemoapi.SessionRow {
	start := time.Now().UnixMilli()
	if fi, err := os.Stat(path); err == nil {
		start = fi.ModTime().UnixMilli()
	}
	return mnemoapi.SessionRow{
		ID:        sid,
		SourceID:  memostore.SourceID,
		Harness:   "gah",
		Project:   projectKeyOf(sid),
		Title:     memostore.SessionTitle(line),
		StartedAt: start,
	}
}

// backfillOnce 首启导入已有会话(幂等:游标在库里,二次启动只补增量)。
func (m *memofeed) backfillOnce(root string) {
	if root == "" {
		return
	}
	m.backfill.Do(func() {
		go func() {
			if !m.open() {
				return
			}
			m.mu.Lock()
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

// Close 停写入器并关库(落完剩余队列)。
func (m *memofeed) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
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

// projectKeyOf 会话文件名里的项目键:<key>.jsonl 或 <key>.<id>.jsonl。
func projectKeyOf(sid string) string {
	if i := strings.Index(sid, "."); i > 0 {
		return sid[:i]
	}
	return sid
}

// itoa 小整数转串(只用于日志文案;同包测试里已有一份同签名的 helper)。

// 会话目录(与 host-cwd-sessions 一致:GAH_HOME/sessions)。
func sessionsDir() string { return filepath.Join(sdk.Home(), "sessions") }
