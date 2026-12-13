// history.go:历史语料的**只读**边界(D14 单一源归属)。
//
// 归属:结论记忆的单一事实源是 gah 自己的 user.md / projects/<key>.md / <key>.jsonl;
// mnemo.db 里的 notes 表在 gah 这边**只读** —— 它装的是从旧库导入的历史笔记,
// 只作检索语料,不参与 pending/accept、不参与注入挑选、不参与 export↔回流。
//
// **唯一的写入口**是 `ImportSyncNDJSON`(`/memory import` 与 web 端点都走它):
// 那是"把这台机器的旧库结论搬过来"的一次性动作,由用户显式发起、不是本包自己的写面 ——
// HistoryNotes 上的 Add/Delete 仍然**恒失败**(见下)。
//
// 为什么要把"不能写"做成代码而不是约定:两边都叫"记忆",一个人改完 md 想"顺手同步进库"
// 是最自然的动作,而那种双向写入会让 export 出来的东西再也分不清是自己写的还是导进来的
// (回流时整段写回 user.md,历史笔记就混进了结论层)。所以写入方法**存在但返回错误**:
// 它给的是一条能读懂的原因,而不是"方法不存在"这种要靠猜的信号。
package memostore

import (
	"errors"
	"fmt"
	"time"
)

// ErrHistoryReadOnly 历史语料(notes)只读。
var ErrHistoryReadOnly = errors.New("历史语料只读:gah 的结论记忆以 user.md/projects/*.md 为唯一事实源")

// HistoryNotes 读侧的历史笔记(检索语料)。
type HistoryNotes struct{ st *Store }

// History 打开历史笔记的读面(只读句柄才能拿到)。
func (s *Store) History() *HistoryNotes { return &HistoryNotes{st: s} }

// SourceHistory 历史语料的来源标记:任何展示历史笔记的地方都必须带上它,
// 否则用户在同一个「记忆」界面上分不出"我确认过的结论"与"从旧库导进来的语料"。
const SourceHistory = "mnemo 历史库"

// Note 一条历史笔记(只列 gah 展示需要的字段)。
type Note struct {
	ID        int64
	Project   string
	Kind      string
	State     string
	Text      string
	CreatedAt int64
	Source    string // 恒为 SourceHistory(字段存在是为了让序列化出去的结果自带出处)
}

// List 列出历史笔记(按时间倒序;limit<=0 = 200)。
func (h *HistoryNotes) List(projectKey string, limit int) ([]Note, error) {
	if limit <= 0 {
		limit = 200
	}
	q := `SELECT id, COALESCE(project,''), COALESCE(kind,''), COALESCE(state,''), text, COALESCE(created_at,0)
	      FROM notes`
	var args []any
	if projectKey != "" {
		q += ` WHERE project = ?1`
		args = append(args, projectKey)
	}
	q += fmt.Sprintf(` ORDER BY created_at DESC LIMIT %d`, limit)
	rows, err := h.st.db.R().Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Note, 0, 16)
	for rows.Next() {
		var n Note
		if err := rows.Scan(&n.ID, &n.Project, &n.Kind, &n.State, &n.Text, &n.CreatedAt); err != nil {
			return nil, err
		}
		n.Source = SourceHistory
		out = append(out, n)
	}
	return out, rows.Err()
}

// Add 写历史笔记 —— **恒失败**,原因见包注释。
//
// 留着这个方法形态,是为了让"想写"的调用点拿到一条明确原因;直接不提供方法的话,
// 下一个人会绕过本包去开写连接。
func (h *HistoryNotes) Add(_, _, _ string) error {
	return fmt.Errorf("%w(要记结论请用 /memory add,它写 projects/<key>.md)", ErrHistoryReadOnly)
}

// Delete 删历史笔记 —— 同样恒失败(历史语料的生命周期由 prune 统一管)。
func (h *HistoryNotes) Delete(_ int64) error {
	return fmt.Errorf("%w(清理历史语料请用 /memory prune)", ErrHistoryReadOnly)
}

// InsertHistoryNoteForTest 测试专用:往 notes 表塞一条历史语料,模拟"从旧库导入"的落盘形态。
//
// 生产写入面**只有一条**:ImportSyncNDJSON(/memory import 与 web 端点都走它)。
// 其余路径(HistoryNotes.Add/Delete)仍恒失败 —— 结论层的事实源是 md/jsonl,notes 只是
// 历史语料。这条 helper 存在的理由是可测:展示层与只读边界要能在**没有**旧库导出的场合
// 验到;它本身不是给生产用的第二条写入口。
func InsertHistoryNoteForTest(s *Store, project, kind, text string) (int64, error) {
	if s == nil || s.db == nil {
		return 0, errors.New("InsertHistoryNoteForTest: 空句柄")
	}
	res, err := s.db.W().Exec(`INSERT INTO notes (project, scope, kind, state, text, created_at, updated_at)
		VALUES (?1,'repo',?2,'accepted',?3, ?4, ?4)`, project, kind, text, time.Now().UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}
