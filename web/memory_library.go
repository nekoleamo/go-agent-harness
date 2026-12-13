// web 会话检索库端点(P4-4i 桌面入口):浏览 / 清理 / 导入 / 库体积。
//
// 与 `/memory prune|history|import` **同一份实现**:两边都调 internal/memostore。
// 面板不是第二套实现 —— 否则「命令清了 3 个会话、面板还显示旧数」这类不一致迟早出现。
//
// 与结论层的关系:这里的四个动作都只碰**会话检索库**(mnemo.db:会话事件 + 导入的历史语料),
// 不动 user.md / projects/*.md。所以端点名用 /api/memory/library,而不是混进 /api/memory
// —— 那会让人以为"清理记忆"把结论也删了。
package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/nekoleamo/go-agent-harness/internal/memory"
	"github.com/nekoleamo/go-agent-harness/internal/memostore"
)

// memoryLibraryView GET /api/memory/library 的响应体。
type memoryLibraryView struct {
	Path    string `json:"path"`
	SizeB   int64  `json:"size_bytes"`
	Exists  bool   `json:"exists"`
	Notes   int    `json:"notes"`
	Facts   int    `json:"facts"`
	Pages   int    `json:"pages"`
	RetDays int    `json:"retention_days"`
	// DefaultExport 默认导出落点(数据根内的时间戳文件名):前端把它填进输入框,
	// 用户改成自己想去的地方即可 —— 不让"路径"变成必须手打一长串的东西。
	DefaultExport string           `json:"default_export_path"`
	Items         []memostore.Note `json:"history"` // 历史语料(只读,带来源标记)
}

// handleMemoryLibrary GET 浏览 / POST 清理与导入。
func (s *Server) handleMemoryLibrary(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		view, err := memoryLibrarySnapshot()
		if err != nil {
			http.Error(w, "读记忆库失败:"+err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, view)
		return
	}
	var body struct {
		Action string `json:"action"`
		Days   int    `json:"days"`
		Path   string `json:"path"`
		// Overwrite 导出时是否允许覆盖已存在的目标(面板上的勾选;默认 false)。
		Overwrite bool `json:"overwrite"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "坏请求体", http.StatusBadRequest)
		return
	}
	switch body.Action {
	case "prune":
		st, err := memostore.Open()
		if err != nil {
			http.Error(w, "记忆库打开失败:"+err.Error(), http.StatusInternalServerError)
			return
		}
		defer st.Close()
		rep, err := st.Prune(body.Days)
		if err != nil {
			http.Error(w, "清理失败:"+err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"sessions": rep.Sessions, "events": rep.Events, "days": rep.Days,
			"message": pruneMessage(rep.Sessions, rep.Events, rep.Days),
		})
	case "export":
		// 结论层的可读导出(与 /memory export 同一实现)。**用户给路径** —— 导出物是
		// 给人看/给人改的文件,落点该由人决定;不给就用默认落点(数据根内)。
		path := strings.TrimSpace(body.Path)
		if path == "" {
			path = memory.DefaultExportPath()
		}
		doc, err := memory.WriteExport(path, memory.ExportWriteOptions{Overwrite: body.Overwrite})
		if err != nil {
			// 两类拒绝要分开:落到结论层是**不能做**(400),目标已存在是**要人再确认**(409)。
			switch {
			case errors.Is(err, memory.ErrExportPathProtected):
				http.Error(w, "导出落点不能是结论层文件(user.md / projects/<项目>.md):"+
					"那是可编辑的事实源,导出物是含全部项目的汇总副本。请换一个路径", http.StatusBadRequest)
			case errors.Is(err, memory.ErrExportExists):
				http.Error(w, "导出目标已存在:"+path+"(要覆盖请在面板上勾选「覆盖已有文件」)", http.StatusConflict)
			default:
				// 写不进去通常是路径问题(目录不存在/没权限):400 让用户改路径
				http.Error(w, "导出失败:"+err.Error(), http.StatusBadRequest)
			}
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"path": path, "entries": doc.Entries, "files": doc.Files,
			"message": "已导出结论层 " + strconv.Itoa(doc.Entries) + " 条(不含历史语料)到 " + path,
		})
	case "import":
		if strings.TrimSpace(body.Path) == "" {
			http.Error(w, "缺少 path(mnemo sync export 的 NDJSON 文件)", http.StatusBadRequest)
			return
		}
		f, err := os.Open(body.Path)
		if err != nil {
			// 打开失败是**用户给的路径问题**(400),不是环境坏了
			http.Error(w, "打不开文件:"+err.Error(), http.StatusBadRequest)
			return
		}
		defer f.Close()
		st, err := memostore.Open()
		if err != nil {
			http.Error(w, "记忆库打开失败:"+err.Error(), http.StatusInternalServerError)
			return
		}
		defer st.Close()
		rep, err := st.ImportSyncNDJSON(f)
		if err != nil {
			http.Error(w, "导入失败(已导入的部分保留):"+err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"notes": rep.Notes, "facts": rep.Facts, "pages": rep.Pages,
			"notes_dup": rep.NotesDup, "facts_dup": rep.FactsDup, "pages_dup": rep.PagesDup,
			"skipped": rep.Skipped,
			"message": "导入完成:笔记 +" + strconv.Itoa(rep.Notes) + "、事实 +" + strconv.Itoa(rep.Facts) +
				"、页 +" + strconv.Itoa(rep.Pages) + "(只读语料,不进上下文)",
		})
	default:
		http.Error(w, "未知动作:只支持 prune|import", http.StatusBadRequest)
	}
}

// pruneMessage 清理回执(与命令面同一句话:面板与命令不该各说各的)。
func pruneMessage(sessions, events, days int) string {
	if sessions == 0 {
		return "无需清理(保留期 " + strconv.Itoa(days) + " 天,没有更早的会话)"
	}
	return "已清理 " + strconv.Itoa(sessions) + " 个会话 / " + strconv.Itoa(events) + " 条事件(保留期 " +
		strconv.Itoa(days) + " 天);结论层记忆未动"
}

// memoryLibrarySnapshot 读一次库状态(只读;库不存在 = 空视图而不是错误)。
func memoryLibrarySnapshot() (memoryLibraryView, error) {
	view := memoryLibraryView{
		Path: memostore.Path(), RetDays: memostore.DefaultRetentionDays,
		Items: []memostore.Note{}, DefaultExport: memory.DefaultExportPath(),
	}
	if !memostore.Exists() {
		return view, nil
	}
	view.Exists = true
	st, err := memostore.OpenRead()
	if err != nil {
		return view, err
	}
	defer st.Close()
	view.SizeB = st.Size()
	if n, f, p, err := st.SyncStats(); err == nil {
		view.Notes, view.Facts, view.Pages = n, f, p
	}
	if items, err := st.History().List("", 50); err == nil {
		view.Items = items
	}
	return view, nil
}
