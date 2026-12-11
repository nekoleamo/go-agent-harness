// Package memostore 是 gah 内嵌记忆引擎(mnemo)的唯一入口。
//
// 定位:会话事件库。**它与结论层不是一回事**(别在实现里合并):
//   - 会话库 = $GAH_HOME/memory/mnemo.db(本包):一次会话的每条消息/工具结果,用于
//     `session_search` 按词检索。可重建(会话 jsonl 是真源),丢了不致命。
//   - 结论层 = $GAH_HOME/memory/user.md + projects/<key>.md + <key>.jsonl(internal/memory):
//     人可读可改的"学到了什么",pending/accept、注入挑选、export↔回流都在那边闭环。
//
// 两条纪律:
//  1. 只经 mnemoapi 门面(不要 import mnemo/internal/*:跨模块 internal 不成立,且会把
//     模型侧闭包拖进二进制);
//  2. 写侧单写者:引擎的写连接已是 MaxOpenConns(1) + WAL + busy_timeout,本包再加一把
//     进程内互斥 + 有界队列的单飞写入器 —— 落盘主线(会话 jsonl)永远不因记忆库慢而卡。
package memostore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nekoleamo/mnemo/mnemoapi"

	"github.com/nekoleamo/go-agent-harness/sdk"
)

// 常量:库文件名与写入批参数。
const (
	dbName = "mnemo.db"
	// SourceID 采集来源标识(gah 恒一条;游标按它存)。
	SourceID = "gah"
	// FlushInterval 攒批上限:写得再少也在 2s 内落库(桌面端"刚聊完就能查到")。
	FlushInterval = 2 * time.Second
	// MaxBatch 单批事件数上限(过大的事务会长时间占住写锁)。
	MaxBatch = 256
	// QueueCap 有界队列:满了就丢最旧的一批并计数,绝不阻塞调用方。
	QueueCap = 1024
)

// Dir 记忆数据根($GAH_HOME/memory)。与 internal/memory 同根、不同文件(见包注释)。
func Dir() string { return filepath.Join(sdk.Home(), "memory") }

// Path 会话库路径(可审计:唯一一处拼 mnemo.db)。
func Path() string { return filepath.Join(Dir(), dbName) }

// Store 会话库句柄。零值不可用,一律经 Open/OpenRead 取得。
type Store struct {
	db   *mnemoapi.DB
	path string
	ro   bool
}

// Open 打开(必要时新建)会话库(读写)。
func Open() (*Store, error) { return OpenAt(Path()) }

// OpenAt 指定路径打开(测试/导入用)。
func OpenAt(path string) (*Store, error) {
	db, err := mnemoapi.Open(path)
	if err != nil {
		return nil, fmt.Errorf("打开记忆库 %s: %w", path, err)
	}
	s := &Store{db: db, path: path}
	// 内嵌口径是**开库即成立**的,不靠调用方记得调:索引裁剪(去 trgm)+ 零模型。
	// 失败就关掉并报错 —— 一个"裁剪没成功但继续跑"的库会悄悄长出 19% 的额外体积。
	if err := Slim(s); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("记忆库瘦身 %s: %w", path, err)
	}
	return s, nil
}

// OpenRead 只读打开:检索路径用它(不迁移、不建库;库不存在返回 sdk.ErrNoMemoryDB 包裹的 os.ErrNotExist)。
func OpenRead() (*Store, error) { return OpenReadAt(Path()) }

// OpenReadAt 指定路径只读打开。
func OpenReadAt(path string) (*Store, error) {
	db, err := mnemoapi.OpenRead(path)
	if err != nil {
		return nil, fmt.Errorf("只读打开记忆库 %s: %w", path, err)
	}
	return &Store{db: db, path: path, ro: true}, nil
}

// Exists 库文件是否存在(桌面端"记忆库未建立"要显式提示,而不是当成空结果)。
func Exists() bool {
	st, err := os.Stat(Path())
	return err == nil && st.Size() > 0
}

// Path 本句柄的库路径。
func (s *Store) Path() string { return s.path }

// ReadOnly 是否只读句柄。
func (s *Store) ReadOnly() bool { return s.ro }

// Close 关闭。
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// ErrReadOnly 只读句柄上的写操作。
var ErrReadOnly = errors.New("记忆库句柄为只读")

// UpsertSession 写一条会话元信息(可重复调用,幂等)。
func (s *Store) UpsertSession(row mnemoapi.SessionRow) error {
	if s.ro {
		return ErrReadOnly
	}
	return s.db.UpsertSession(row)
}

// InsertEvents 批量写事件(引擎侧单事务 + 去重口径由调用方保证)。
func (s *Store) InsertEvents(rows []mnemoapi.EventRow) (int, error) {
	if s.ro {
		return 0, ErrReadOnly
	}
	if len(rows) == 0 {
		return 0, nil
	}
	return s.db.InsertEvents(rows)
}

// EnsureSource 登记采集来源(gah 恒一条)。
func (s *Store) EnsureSource(id, root string) error {
	if s.ro {
		return ErrReadOnly
	}
	return s.db.UpsertSource(mnemoapi.Source{ID: id, Kind: "harness", Root: root})
}

// LoadCursor/SaveCursor 采集游标:记录"这个来源已经吃到哪一行",重启不重复导入。
func (s *Store) LoadCursor(sourceID string) (string, error) { return s.db.LoadCursor(sourceID) }

// SaveCursor 保存采集游标。
func (s *Store) SaveCursor(sourceID, cursor string) error {
	if s.ro {
		return ErrReadOnly
	}
	return s.db.SaveCursor(sourceID, cursor)
}

// —— 召回 ——

// Recall 一次检索(恒 base 档:纯 FTS + cjk,零模型)。库为空时返回空集,不报错。
func (s *Store) Recall(ctx context.Context, query string, limit int) ([]mnemoapi.Hit, error) {
	opt := mnemoapi.DefaultOptions()
	if limit > 0 {
		opt.Limit = limit
	}
	hits, _, err := mnemoapi.Recall(ctx, mnemoapi.NewRecaller(s.db), query, opt)
	return hits, err
}

// —— 异步写时直通(4c)——

// Writer 有界队列 + 单飞批量写入器。Append 只入队(不阻塞),后台按 FlushInterval/MaxBatch 落库。
type Writer struct {
	st   *Store
	mu   sync.Mutex
	q    []mnemoapi.EventRow
	cond *sync.Cond
	stop chan struct{}
	done chan struct{}

	sessions map[string]mnemoapi.SessionRow // 待 upsert 的会话元信息(同 key 覆盖)
	dropped  int64                          // 队列满被丢弃的事件数(可观测,不静默)
	failed   int64                          // 写库失败次数(只告警,不阻塞主线)
	onErr    func(error)
	once     sync.Once
}

// NewWriter 起一个写入器(调用方负责 Close)。
//
// onErr 收到的是"写库失败"这类不该打断会话、但不该静默的错误;可为 nil。
func NewWriter(st *Store, onErr func(error)) *Writer {
	w := &Writer{st: st, stop: make(chan struct{}), done: make(chan struct{}), sessions: map[string]mnemoapi.SessionRow{}, onErr: onErr}
	w.cond = sync.NewCond(&w.mu)
	go w.loop()
	return w
}

// Append 入队事件(非阻塞)。队列满时丢**最旧**的一条:宁可丢历史,不要让当前会话卡住。
func (w *Writer) Append(rows ...mnemoapi.EventRow) {
	if w == nil || len(rows) == 0 {
		return
	}
	w.mu.Lock()
	for _, r := range rows {
		if len(w.q) >= QueueCap {
			w.q = w.q[1:]
			w.dropped++
		}
		w.q = append(w.q, r)
	}
	full := len(w.q) >= MaxBatch
	w.mu.Unlock()
	if full {
		w.cond.Signal()
	}
}

// Session 登记/更新会话元信息(下次 flush 一并写)。
func (w *Writer) Session(row mnemoapi.SessionRow) {
	if w == nil || row.ID == "" {
		return
	}
	w.mu.Lock()
	w.sessions[row.ID] = row
	w.mu.Unlock()
}

// Stats 可观测计数:丢弃/失败条数(桌面端诊断区显示)。
func (w *Writer) Stats() (dropped, failed int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.dropped, w.failed
}

// Flush 立即把队列写掉(测试与"关闭前"用)。
func (w *Writer) Flush() {
	if w == nil {
		return
	}
	w.mu.Lock()
	rows := w.q
	w.q = nil
	sess := w.sessions
	w.sessions = map[string]mnemoapi.SessionRow{}
	w.mu.Unlock()

	for _, s := range sess {
		if err := w.st.UpsertSession(s); err != nil {
			w.fail(err)
		}
	}
	if len(rows) == 0 {
		return
	}
	for len(rows) > 0 {
		n := MaxBatch
		if len(rows) < n {
			n = len(rows)
		}
		if _, err := w.st.InsertEvents(rows[:n]); err != nil {
			w.fail(err)
		}
		rows = rows[n:]
	}
}

func (w *Writer) fail(err error) {
	w.mu.Lock()
	w.failed++
	w.mu.Unlock()
	if w.onErr != nil {
		w.onErr(err)
	}
}

func (w *Writer) loop() {
	defer close(w.done)
	t := time.NewTicker(FlushInterval)
	defer t.Stop()
	for {
		select {
		case <-w.stop:
			w.Flush()
			return
		case <-t.C:
			w.Flush()
		}
	}
}

// Close 停止后台写入器并落完剩余队列(幂等)。
func (w *Writer) Close() error {
	if w == nil {
		return nil
	}
	w.once.Do(func() {
		close(w.stop)
		<-w.done
	})
	return nil
}
