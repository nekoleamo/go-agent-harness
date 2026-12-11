// prune.go:会话库的保留期与清理(P4-4i)。
//
// 为什么要有它:写时直通意味着库会一直长(每轮 3~6 条事件)。默认保留 180 天 ——
// 够用户"三个月前那个问题怎么解的"这类回忆,又不至于让库无尽增长。
//
// 清理口径:
//   - 按会话的**最后活动时间**判定(不是开始时间):一次跨越半年的长会话不该被腰斩;
//   - 删会话连带事件(外键级联在 mnemo 侧维护),不做"只删事件留会话"的半截清理
//     (那会让"最近会话"列表里出现一打开就空的条目);
//   - 返回删了多少(供 /memory prune 与桌面面板显示),不静默。
package memostore

import (
	"fmt"
	"os"
	"time"
)

// DefaultRetentionDays 默认保留期(天)。
const DefaultRetentionDays = 180

// PruneReport 一次清理的结果。
type PruneReport struct {
	Days     int // 保留期(天)
	Sessions int // 删掉的会话数
	Events   int // 删掉的事件数
	Cutoff   int64
}

// Prune 删掉最后活动时间早于 keepDays 天的会话(keepDays<=0 用默认值)。
//
// 幂等:重复调用结果一致;不动历史笔记(notes 的生命周期与语料治理是另一件事)。
func (s *Store) Prune(keepDays int) (PruneReport, error) {
	if s.ro {
		return PruneReport{}, ErrReadOnly
	}
	if keepDays <= 0 {
		keepDays = DefaultRetentionDays
	}
	cutoff := time.Now().Add(-time.Duration(keepDays) * 24 * time.Hour).UnixMilli()
	rep := PruneReport{Days: keepDays, Cutoff: cutoff}

	// 会话的最后活动 = max(ended_at, started_at)(ended_at 为 0 时退回 started_at)。
	// 先取待删 id 再删:一步 DELETE 拿不到事件条数,而"删了多少"必须报得出来。
	rows, err := s.db.R().Query(`SELECT id FROM sessions
		WHERE COALESCE(ended_at,0) < ?1 AND COALESCE(started_at,0) < ?1`, cutoff)
	if err != nil {
		return rep, fmt.Errorf("列出待清理会话: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return rep, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) == 0 {
		return rep, nil
	}

	// 事件条数先数后删(与删除同一个事务外的只读连接:计数只用于展示,允许极小误差)。
	for _, id := range ids {
		var n int
		if err := s.db.R().QueryRow(`SELECT COUNT(*) FROM events WHERE session_id = ?1`, id).Scan(&n); err == nil {
			rep.Events += n
		}
	}
	for _, id := range ids {
		if _, err := s.db.W().Exec(`DELETE FROM events WHERE session_id = ?1`, id); err != nil {
			return rep, fmt.Errorf("清理会话 %s 的事件: %w", id, err)
		}
		if _, err := s.db.W().Exec(`DELETE FROM sessions WHERE id = ?1`, id); err != nil {
			return rep, fmt.Errorf("清理会话 %s: %w", id, err)
		}
		rep.Sessions++
	}
	// 事件删完后把 FTS 索引重建一次:external-content 表不重建会留下"指向已删行"的索引项
	// (查询时命中一个已经不存在的事件 → 召回结果里出现空壳会话)。
	if _, err := s.db.W().Exec(`INSERT INTO events_fts(events_fts) VALUES('rebuild')`); err != nil {
		return rep, fmt.Errorf("重建 fts 索引: %w", err)
	}
	return rep, nil
}

// Size 库文件字节数(桌面端面板显示"记忆库多大";不存在 = 0)。
func (s *Store) Size() int64 {
	if s == nil || s.path == "" {
		return 0
	}
	if fi, err := os.Stat(s.path); err == nil {
		return fi.Size()
	}
	return 0
}
