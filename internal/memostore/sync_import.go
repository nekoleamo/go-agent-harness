// sync_import.go:把旧库导出的 NDJSON(结论层)**一次性**导入本机记忆库(P4-4g)。
//
// 口径(照抄 D14,别在这里自由发挥):
//   - 只导入 **notes / facts / pages** 三类:它们是"结论层的语料",能被人检索到;
//   - **不导入 session_queries(合成问)**:合成问是按会话建索引的,而它对端会话的事件
//     不在本机 —— 导进来只会得到一堆指向不存在会话的行(base 档拿不到任何收益,
//     反而让 doctor 报一堆孤儿)。等哪天把会话也灌进来再补这条;
//   - 不搬原始 transcript(几百 MB,且它本来就在那台机器上);
//   - 导入的记录**只读**:它们不参与 pending/accept、不进注入挑选、不参与 export 回流,
//     命中时带来源标记(SourceHistory)。
//
// 幂等:按内容认领(note = project+kind+正文;fact = project+subject+claim;
// page = project+slug),重复导入不会翻倍 —— 这条是"先导一次试试看"能被允许的前提。
package memostore

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/nekoleamo/mnemo/mnemoapi"
)

// ImportReport 一次同步导入的结果(命令面与桌面端都要显示它)。
type ImportReport struct {
	Notes    int // 新导入的笔记
	Facts    int // 新导入的事实
	Pages    int // 新导入的页
	NotesDup int // 已在库里(按内容认领)
	FactsDup int
	PagesDup int
	Skipped  int // 本批不导的类别(合成问/声明边等)与坏行
	Lines    int
}

// syncItem 一行 NDJSON(与 mnemo sync export 的形状一致;只取我们关心的字段)。
type syncItem struct {
	Kind   string          `json:"kind"`
	Note   *syncNote       `json:"note"`
	Fact   *syncFact       `json:"fact"`
	Page   *syncPage       `json:"page"`
	Query  json.RawMessage `json:"query"`
	Origin string          `json:"origin"`
}

type syncNote struct {
	Project   string `json:"project"`
	Scope     string `json:"scope"`
	Kind      string `json:"kind"`
	State     string `json:"state"`
	Text      string `json:"text"`
	Tags      string `json:"tags"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

type syncFact struct {
	Project string `json:"project"`
	Subject string `json:"subject"`
	Claim   string `json:"claim"`
	State   string `json:"state"`
	ValidAt int64  `json:"valid_at"`
	BuiltAt int64  `json:"built_at"`
	Model   string `json:"model"`
}

type syncPage struct {
	Project   string `json:"project"`
	Folder    string `json:"folder"`
	Slug      string `json:"slug"`
	Question  string `json:"question"`
	ContentMD string `json:"content_md"`
	Keywords  string `json:"keywords"`
	Source    string `json:"source"`
	UpdatedAt int64  `json:"updated_at"`
}

// ImportSyncNDJSON 读 NDJSON 并导入(读写句柄;只读句柄返回 ErrReadOnly)。
//
// 遇坏行:计数 Skipped 并继续 —— 一份 4 MiB 的导出不该因为末尾一行截断就整批失败。
func (s *Store) ImportSyncNDJSON(r io.Reader) (ImportReport, error) {
	if s.ro {
		return ImportReport{}, ErrReadOnly
	}
	rep := ImportReport{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 8<<20) // 单行可能是一条长笔记;8 MiB 足够,超了算坏行
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		rep.Lines++
		var it syncItem
		if err := json.Unmarshal([]byte(line), &it); err != nil {
			rep.Skipped++
			continue
		}
		switch it.Kind {
		case "note":
			if it.Note == nil || strings.TrimSpace(it.Note.Text) == "" {
				rep.Skipped++
				continue
			}
			ok, err := s.importNote(*it.Note)
			if err != nil {
				return rep, err
			}
			if ok {
				rep.Notes++
			} else {
				rep.NotesDup++
			}
		case "fact":
			if it.Fact == nil || strings.TrimSpace(it.Fact.Claim) == "" || strings.TrimSpace(it.Fact.Subject) == "" {
				rep.Skipped++
				continue
			}
			ok, err := s.importFact(*it.Fact)
			if err != nil {
				return rep, err
			}
			if ok {
				rep.Facts++
			} else {
				rep.FactsDup++
			}
		case "page":
			if it.Page == nil || strings.TrimSpace(it.Page.Question) == "" {
				rep.Skipped++
				continue
			}
			ok, err := s.importPage(*it.Page)
			if err != nil {
				return rep, err
			}
			if ok {
				rep.Pages++
			} else {
				rep.PagesDup++
			}
		default:
			// session_query / note_rel / card 等:本批不导(见文件头口径)。
			rep.Skipped++
		}
	}
	if err := sc.Err(); err != nil && !errors.Is(err, io.EOF) {
		return rep, fmt.Errorf("读同步文件: %w", err)
	}
	return rep, nil
}

func (s *Store) importNote(n syncNote) (bool, error) {
	kind := strings.TrimSpace(n.Kind)
	if kind == "" {
		kind = "fact"
	}
	project := strings.TrimSpace(n.Project)
	if project == "" {
		project = "*"
	}
	text := strings.TrimSpace(n.Text)
	var have int
	if err := s.db.R().QueryRow(`SELECT COUNT(*) FROM notes
		WHERE COALESCE(project,'') = ?1 AND COALESCE(kind,'') = ?2 AND text = ?3`,
		project, kind, text).Scan(&have); err != nil {
		return false, err
	}
	if have > 0 {
		return false, nil
	}
	state := strings.TrimSpace(n.State)
	if state == "" {
		state = "accepted"
	}
	created := n.CreatedAt
	if created == 0 {
		created = time.Now().UnixMilli()
	}
	updated := n.UpdatedAt
	if updated == 0 {
		updated = created
	}
	_, err := s.db.W().Exec(`INSERT INTO notes (project, scope, kind, state, text, text_bigram, tags_json,
			pinned, created_at, updated_at)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, 0, ?8, ?9)`,
		project, orDefault(n.Scope, "local"), kind, state, text, bigrams(text), nullIfEmpty(n.Tags), created, updated)
	return err == nil, err
}

func (s *Store) importFact(f syncFact) (bool, error) {
	project := strings.TrimSpace(f.Project)
	subject := strings.TrimSpace(f.Subject)
	claim := strings.TrimSpace(f.Claim)
	var have int
	if err := s.db.R().QueryRow(`SELECT COUNT(*) FROM facts
		WHERE COALESCE(project,'') = ?1 AND subject = ?2 AND claim = ?3`, project, subject, claim).Scan(&have); err != nil {
		return false, err
	}
	if have > 0 {
		return false, nil
	}
	built := f.BuiltAt
	if built == 0 {
		built = time.Now().UnixMilli()
	}
	_, err := s.db.W().Exec(`INSERT INTO facts (project, subject, claim, state, built_at, valid_at, model)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7)`,
		project, subject, claim, orDefault(f.State, "active"), built, f.ValidAt, f.Model)
	return err == nil, err
}

func (s *Store) importPage(p syncPage) (bool, error) {
	project := strings.TrimSpace(p.Project)
	slug := strings.TrimSpace(p.Slug)
	var have int
	if err := s.db.R().QueryRow(`SELECT COUNT(*) FROM pages
		WHERE COALESCE(project,'') = ?1 AND slug = ?2`, project, slug).Scan(&have); err != nil {
		return false, err
	}
	if have > 0 {
		return false, nil
	}
	updated := p.UpdatedAt
	if updated == 0 {
		updated = time.Now().UnixMilli()
	}
	_, err := s.db.W().Exec(`INSERT INTO pages (project, folder, slug, question, content_md, keywords,
			source, text_bigram, updated_at)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9)`,
		project, orDefault(p.Folder, "/"), slug, p.Question, p.ContentMD, p.Keywords,
		orDefault(p.Source, "manual"), bigrams(p.Question+" "+p.Keywords), updated)
	return err == nil, err
}

// bigrams 中文 bigram 预切:直接转发引擎实现(mnemoapi.Bigrams)。
//
// 不自己写一份:这一列是 notes_cjk 的 external content,形状与引擎不一致时那条记录
// 永远搜不到,而且**不报错**(静默失效)。
func bigrams(s string) string { return mnemoapi.NoteBigram(s) }

func orDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func nullIfEmpty(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

// SyncStats 本机库里"历史语料"的量(导入后给用户看一眼)。
func (s *Store) SyncStats() (notes, facts, pages int, err error) {
	row := s.db.R().QueryRow(`SELECT
		(SELECT COUNT(*) FROM notes), (SELECT COUNT(*) FROM facts), (SELECT COUNT(*) FROM pages)`)
	err = row.Scan(&notes, &facts, &pages)
	return
}
