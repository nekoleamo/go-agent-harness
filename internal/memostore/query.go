// query.go:检索面的封装。**唯一**的检索实现是内嵌引擎(base 档,零模型);
// 这里只做三件引擎不提供的事:按项目收窄、取会话事件数(结果里的 frames)、列最近会话。
package memostore

import (
	"context"
	"strings"

	"github.com/nekoleamo/mnemo/mnemoapi"
)

// Query 检索会话。projectKey 非空 = 只返回该项目的会话(scope=workspace 的落地方式)。
func (s *Store) Query(ctx context.Context, query string, limit int, projectKey string) ([]mnemoapi.Hit, error) {
	if strings.TrimSpace(query) == "" {
		return s.Recent(limit, projectKey)
	}
	// 收窄到项目时多要一些:引擎按会话打分排序,项目过滤在它之后 —— 少要会让
	// 别的项目的命中把名额占掉(与 mnemo 自己 "Exclude 会在候选阶段放宽 limit" 同理)。
	n := limit
	if projectKey != "" {
		n = limit * 4
		if n < 20 {
			n = 20
		}
	}
	hits, err := s.Recall(ctx, query, n)
	if err != nil {
		return nil, err
	}
	if projectKey == "" {
		return trimHits(hits, limit), nil
	}
	out := make([]mnemoapi.Hit, 0, limit)
	for _, h := range hits {
		if h.Project != projectKey {
			continue
		}
		out = append(out, h)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// Recent 最近会话(空查询模式)。按开始时间倒序。
func (s *Store) Recent(limit int, projectKey string) ([]mnemoapi.Hit, error) {
	q := `SELECT id, COALESCE(project,''), COALESCE(title,''), COALESCE(started_at,0),
	             COALESCE((SELECT COUNT(*) FROM events e WHERE e.session_id = s.id), 0)
	      FROM sessions s`
	var args []any
	if projectKey != "" {
		q += ` WHERE COALESCE(project,'') = ?1`
		args = append(args, projectKey)
	}
	q += ` ORDER BY started_at DESC LIMIT ?` + itoaArg(len(args)+1)
	args = append(args, limit)

	rows, err := s.db.R().Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]mnemoapi.Hit, 0, limit)
	for rows.Next() {
		var h mnemoapi.Hit
		var frames int
		if err := rows.Scan(&h.SessionID, &h.Project, &h.Title, &h.StartedAt, &frames); err != nil {
			return nil, err
		}
		h.Matches = frames // 空查询模式下 matches 表示"这个会话有多少条事件"
		out = append(out, h)
	}
	return out, rows.Err()
}

// Frames 各会话的事件条数(结果里的 frames 字段;只查命中的那几个会话,不做全表扫)。
func (s *Store) Frames(sessionIDs []string) (map[string]int, error) {
	out := map[string]int{}
	if len(sessionIDs) == 0 {
		return out, nil
	}
	q := `SELECT session_id, COUNT(*) FROM events WHERE session_id IN (?` + strings.Repeat(",?", len(sessionIDs)-1) + `) GROUP BY session_id`
	args := make([]any, len(sessionIDs))
	for i, id := range sessionIDs {
		args[i] = id
	}
	rows, err := s.db.R().Query(q, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return out, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

func trimHits(hits []mnemoapi.Hit, limit int) []mnemoapi.Hit {
	if limit > 0 && len(hits) > limit {
		return hits[:limit]
	}
	return hits
}

// itoaArg 绑定参数序号(sqlite 用 ?N)。只服务本文件里的两处拼接。
func itoaArg(n int) string {
	if n <= 0 {
		return "1"
	}
	var b [4]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
