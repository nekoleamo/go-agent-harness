// sheets.go:Starlark 表格 API(P3-3e)—— 让配方在沙箱里读表、写表、对位、聚合、求差集。
//
// 为什么放在 workflow 里而不是"让模型自己算":对账的核心动作是 **join + 差额**。让模型读两屏
// 文本再手算,错一分钱就白做;而把这几步做成配方里的函数,算数交给解释器,模型只负责
// "口径对不对、差异怎么解释"。
//
// 能力来自 ctx.sheets(host-docview 提供),所以本插件不 import 任何 internal/*(红线)。
// 未装配 ctx.sheets 时:sheet_read/sheet_write **显式报错**(能力不存在 ≠ 静默给空表),
// 而 sheet_join / sheet_diff / sheet_group 是纯函数(只吃已读出来的行),照常可用。
package toolworkflow

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/nekoleamo/go-agent-harness/sdk"
	"go.starlark.net/starlark"
)

// sheetBuiltins 把表格函数挂进 predeclared(名字加 sheet_ 前缀,免与工具同名冲突)。
func (w *WorkflowTool) sheetBuiltins(ctx context.Context, out starlark.StringDict) {
	// sheet_read(path, sheet="", row=0, col=0, rows=0, cols=0) → {"cells": [[...]], ...}
	out["sheet_read"] = starlark.NewBuiltin("sheet_read", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if w.sheets == nil {
			return nil, fmt.Errorf("sheet_read: 宿主未装配表格服务(ctx.sheets)")
		}
		path, err := argString(args, kwargs, 0, "path")
		if err != nil {
			return nil, err
		}
		req := sdk.SheetRangeRequest{Path: path}
		if v, ok, err := kwString(kwargs, "sheet"); err != nil {
			return nil, err
		} else if ok {
			req.Sheet = v
		}
		for _, f := range []struct {
			name string
			dst  *int
		}{{"row", &req.Row}, {"col", &req.Col}, {"rows", &req.Rows}, {"cols", &req.Cols}} {
			if n, ok, err := kwInt(kwargs, f.name); err != nil {
				return nil, err
			} else if ok {
				*f.dst = n
			}
		}
		res, rerr := w.sheets.ReadRange(ctx, req)
		if rerr != nil {
			return nil, rerr
		}
		rows := make([]starlark.Value, 0, len(res.Cells))
		for _, r := range res.Cells {
			line := make([]starlark.Value, 0, len(r))
			for _, c := range r {
				line = append(line, starlark.String(c))
			}
			rows = append(rows, starlark.NewList(line))
		}
		return rowSet(res.Sheet, rows, res.TotalRows, res.TotalCols, res.Truncated, res.Warnings), nil
	})

	// sheet_write(path, rows=[...], sheet="Sheet1", overwrite=False) → 写一张表;或多表:
	// sheet_write(path, sheets=[{name, rows, col_widths?, freeze_row?, auto_filter?}], overwrite=?)
	out["sheet_write"] = starlark.NewBuiltin("sheet_write", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if w.sheets == nil {
			return nil, fmt.Errorf("sheet_write: 宿主未装配表格服务(ctx.sheets)")
		}
		path, err := argString(args, kwargs, 0, "path")
		if err != nil {
			return nil, err
		}
		overwrite := false
		if b, ok, err := kwBool(kwargs, "overwrite"); err != nil {
			return nil, err
		} else if ok {
			overwrite = b
		}
		var book sdk.SheetBook
		if v, err := kwValue(kwargs, "sheets"); err != nil {
			return nil, err
		} else if v != nil {
			book, err = bookFromValue(v)
			if err != nil {
				return nil, err
			}
		} else {
			rows, err := kwValue(kwargs, "rows")
			if err != nil {
				return nil, err
			}
			if rows == nil {
				// 也允许位置参数第 2 个是 rows
				if len(args) >= 2 {
					rows = args[1]
				} else {
					return nil, fmt.Errorf("sheet_write: 需要 rows=[...] 或 sheets=[{...}]")
				}
			}
			name := "Sheet1"
			if v, ok, err := kwString(kwargs, "sheet"); err != nil {
				return nil, err
			} else if ok && v != "" {
				name = v
			}
			sd, err := sheetFromRows(name, rows)
			if err != nil {
				return nil, err
			}
			book = sdk.SheetBook{Sheets: []sdk.SheetData{sd}}
		}
		if err := w.sheets.Write(ctx, path, book, overwrite); err != nil {
			return nil, err
		}
		return starlark.String(path), nil
	})

	// sheet_join(a, b, key=0) → 内连接:按 key 列对齐,行形状 [key, a 其余列..., b 其余列...]。
	out["sheet_join"] = starlark.NewBuiltin("sheet_join", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		a, b, key, err := joinArgs(args, kwargs)
		if err != nil {
			return nil, err
		}
		ia, ib := indexByKey(a, key), indexByKey(b, key)
		keys := sortedKeys(ia)
		var outRows []starlark.Value
		for _, k := range keys {
			rb, ok := ib[k]
			if !ok {
				continue
			}
			row := []starlark.Value{starlark.String(k)}
			row = append(row, withoutCol(ia[k], key)...)
			row = append(row, withoutCol(rb, key)...)
			outRows = append(outRows, starlark.NewList(row))
		}
		return starlark.NewList(outRows), nil
	})

	// sheet_diff(a, b, key=0) → 只在一边键: [{key, side:"a"|"b", row:[...]}]
	out["sheet_diff"] = starlark.NewBuiltin("sheet_diff", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		a, b, key, err := joinArgs(args, kwargs)
		if err != nil {
			return nil, err
		}
		ia, ib := indexByKey(a, key), indexByKey(b, key)
		var outRows []starlark.Value
		for _, k := range sortedKeys(ia) {
			if _, ok := ib[k]; !ok {
				outRows = append(outRows, starlark.NewList([]starlark.Value{starlark.String(k), starlark.String("a"), copyRow(ia[k])}))
			}
		}
		for _, k := range sortedKeys(ib) {
			if _, ok := ia[k]; !ok {
				outRows = append(outRows, starlark.NewList([]starlark.Value{starlark.String(k), starlark.String("b"), copyRow(ib[k])}))
			}
		}
		return starlark.NewList(outRows), nil
	})

	// sheet_group(rows, key=0, value=1, op="sum") → [{key, value}](sum/count/avg/min/max)
	out["sheet_group"] = starlark.NewBuiltin("sheet_group", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("sheet_group: 需要 rows")
		}
		rows, err := rowsOf(args[0])
		if err != nil {
			return nil, err
		}
		key, value, op := 0, 1, "sum"
		if n, ok, err := kwInt(kwargs, "key"); err != nil {
			return nil, err
		} else if ok {
			key = n
		}
		if n, ok, err := kwInt(kwargs, "value"); err != nil {
			return nil, err
		} else if ok {
			value = n
		}
		if s, ok, err := kwString(kwargs, "op"); err != nil {
			return nil, err
		} else if ok && s != "" {
			op = strings.ToLower(s)
		}
		type agg struct {
			sum   float64
			n     int
			min   float64
			max   float64
			first bool
		}
		groups := map[string]*agg{}
		order := []string{}
		for _, r := range rows {
			if key >= len(r) {
				continue
			}
			k := cellText(r[key])
			g, ok := groups[k]
			if !ok {
				g = &agg{}
				groups[k] = g
				order = append(order, k)
			}
			g.n++
			if value < len(r) {
				if f, ok := parseNum(cellText(r[value])); ok {
					g.sum += f
					if !g.first {
						g.min, g.max, g.first = f, f, true
					} else {
						g.min = math.Min(g.min, f)
						g.max = math.Max(g.max, f)
					}
				}
			}
		}
		sort.Strings(order)
		var outRows []starlark.Value
		for _, k := range order {
			g := groups[k]
			var v float64
			switch op {
			case "sum":
				v = g.sum
			case "count":
				v = float64(g.n)
			case "avg":
				if g.n > 0 {
					v = g.sum / float64(g.n)
				}
			case "min":
				v = g.min
			case "max":
				v = g.max
			default:
				return nil, fmt.Errorf("sheet_group: 不支持的 op %q(可用 sum/count/avg/min/max)", op)
			}
			outRows = append(outRows, starlark.NewList([]starlark.Value{
				starlark.String(k), starlark.String(strconv.FormatFloat(v, 'f', -1, 64)),
			}))
		}
		return starlark.NewList(outRows), nil
	})
}

// —— 值转换小工具 ——

// rowSet sheet_read 的返回值:既是行列表,也带元信息(用 dict 形态便于配方自检)。
func rowSet(sheet string, rows []starlark.Value, totalRows, totalCols int, truncated bool, warns []string) starlark.Value {
	wl := make([]starlark.Value, 0, len(warns))
	for _, w := range warns {
		wl = append(wl, starlark.String(w))
	}
	d := starlark.NewDict(5)
	_ = d.SetKey(starlark.String("sheet"), starlark.String(sheet))
	_ = d.SetKey(starlark.String("cells"), starlark.NewList(rows))
	_ = d.SetKey(starlark.String("total_rows"), starlark.MakeInt(totalRows))
	_ = d.SetKey(starlark.String("total_cols"), starlark.MakeInt(totalCols))
	_ = d.SetKey(starlark.String("truncated"), starlark.Bool(truncated))
	if len(wl) > 0 {
		_ = d.SetKey(starlark.String("warnings"), starlark.NewList(wl))
	}
	return d
}

func kwValue(kwargs []starlark.Tuple, name string) (starlark.Value, error) {
	for _, kv := range kwargs {
		if s, ok := kv[0].(starlark.String); ok && string(s) == name {
			return kv[1], nil
		}
	}
	return nil, nil
}

func kwString(kwargs []starlark.Tuple, name string) (string, bool, error) {
	v, err := kwValue(kwargs, name)
	if err != nil || v == nil {
		return "", false, err
	}
	s, ok := starlark.AsString(v)
	if !ok {
		return "", false, fmt.Errorf("参数 %s 应为字符串", name)
	}
	return s, true, nil
}

func kwInt(kwargs []starlark.Tuple, name string) (int, bool, error) {
	v, err := kwValue(kwargs, name)
	if err != nil || v == nil {
		return 0, false, err
	}
	n, ok := v.(starlark.Int)
	if !ok {
		return 0, false, fmt.Errorf("参数 %s 应为整数", name)
	}
	i, ok := n.Int64()
	if !ok {
		return 0, false, fmt.Errorf("参数 %s 超出范围", name)
	}
	return int(i), true, nil
}

func kwBool(kwargs []starlark.Tuple, name string) (bool, bool, error) {
	v, err := kwValue(kwargs, name)
	if err != nil || v == nil {
		return false, false, err
	}
	b, ok := v.(starlark.Bool)
	if !ok {
		return false, false, fmt.Errorf("参数 %s 应为布尔", name)
	}
	return bool(b), true, nil
}

func argString(args starlark.Tuple, kwargs []starlark.Tuple, idx int, name string) (string, error) {
	if idx < len(args) {
		if s, ok := starlark.AsString(args[idx]); ok {
			return s, nil
		}
		return "", fmt.Errorf("第 %d 个参数应为字符串", idx+1)
	}
	if s, ok, err := kwString(kwargs, name); err != nil {
		return "", err
	} else if ok {
		return s, nil
	}
	return "", fmt.Errorf("缺少必填参数 %s", name)
}

// rowsOf starlark 的行集(列表的列表)→ [][]starlark.Value。
func rowsOf(v starlark.Value) ([][]starlark.Value, error) {
	l, ok := v.(*starlark.List)
	if !ok {
		return nil, fmt.Errorf("需要行列表(list of list),得到 %s", v.Type())
	}
	out := make([][]starlark.Value, 0, l.Len())
	for i := 0; i < l.Len(); i++ {
		inner, ok := l.Index(i).(*starlark.List)
		if !ok {
			return nil, fmt.Errorf("第 %d 行不是列表(%s)", i+1, l.Index(i).Type())
		}
		row := make([]starlark.Value, 0, inner.Len())
		for j := 0; j < inner.Len(); j++ {
			row = append(row, inner.Index(j))
		}
		out = append(out, row)
	}
	return out, nil
}

// joinArgs sheet_join / sheet_diff 的公共入参。
func joinArgs(args starlark.Tuple, kwargs []starlark.Tuple) ([][]starlark.Value, [][]starlark.Value, int, error) {
	if len(args) < 2 {
		return nil, nil, 0, fmt.Errorf("需要两张表:a, b")
	}
	a, err := rowsOf(args[0])
	if err != nil {
		return nil, nil, 0, err
	}
	b, err := rowsOf(args[1])
	if err != nil {
		return nil, nil, 0, err
	}
	key := 0
	if n, ok, err := kwInt(kwargs, "key"); err != nil {
		return nil, nil, 0, err
	} else if ok {
		key = n
	}
	if key < 0 {
		return nil, nil, 0, fmt.Errorf("key 列不能为负")
	}
	return a, b, key, nil
}

// indexByKey 按 key 列建索引(同键保留首行 —— 与 Excel 的 VLOOKUP 口径一致)。
func indexByKey(rows [][]starlark.Value, key int) map[string][]starlark.Value {
	out := map[string][]starlark.Value{}
	for _, r := range rows {
		if key >= len(r) {
			continue
		}
		k := cellText(r[key])
		if k == "" {
			continue
		}
		if _, ok := out[k]; !ok {
			out[k] = r
		}
	}
	return out
}

func sortedKeys(m map[string][]starlark.Value) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// withoutCol 去掉 key 列(join 结果里 key 只出现一次)。
func withoutCol(row []starlark.Value, key int) []starlark.Value {
	out := make([]starlark.Value, 0, len(row))
	for i, v := range row {
		if i == key {
			continue
		}
		out = append(out, v)
	}
	return out
}

func copyRow(row []starlark.Value) starlark.Value {
	out := make([]starlark.Value, len(row))
	copy(out, row)
	return starlark.NewList(out)
}

// cellText 单元格 → 字符串(数字按最短十进制,不引入科学计数噪声)。
func cellText(v starlark.Value) string {
	switch t := v.(type) {
	case starlark.String:
		return string(t)
	case starlark.Int:
		return t.String()
	case starlark.Float:
		return strconv.FormatFloat(float64(t), 'f', -1, 64)
	case starlark.Bool:
		if bool(t) {
			return "TRUE"
		}
		return "FALSE"
	case starlark.NoneType:
		return ""
	}
	return v.String()
}

// parseNum 字符串 → 数字(去千分位、容忍百分号)。
func parseNum(s string) (float64, bool) {
	t := strings.TrimSpace(s)
	if t == "" {
		return 0, false
	}
	pct := strings.HasSuffix(t, "%")
	t = strings.TrimSuffix(t, "%")
	t = strings.ReplaceAll(t, ",", "")
	f, err := strconv.ParseFloat(t, 64)
	if err != nil {
		return 0, false
	}
	if pct {
		f /= 100
	}
	return f, true
}

// sheetFromRows 行 + 表名 → SheetData(starlark 值按类型落成文本/数值)。
func sheetFromRows(name string, v starlark.Value) (sdk.SheetData, error) {
	rows, err := rowsOf(v)
	if err != nil {
		return sdk.SheetData{}, err
	}
	out := sdk.SheetData{Name: name}
	for _, r := range rows {
		line := make([]sdk.SheetCell, 0, len(r))
		for _, c := range r {
			line = append(line, cellFromValue(c))
		}
		out.Rows = append(out.Rows, line)
	}
	return out, nil
}

// cellFromValue starlark 值 → 单元格:数字进 Number(保真字符串),其余进 Text;
// dict 允许 {text|number|formula|cached|format|colspan|rowspan} 精细指定。
func cellFromValue(v starlark.Value) sdk.SheetCell {
	switch t := v.(type) {
	case starlark.Int:
		return sdk.SheetCell{Number: t.String()}
	case starlark.Float:
		return sdk.SheetCell{Number: strconv.FormatFloat(float64(t), 'f', -1, 64)}
	case starlark.NoneType:
		return sdk.SheetCell{}
	case *starlark.Dict:
		var c sdk.SheetCell
		if s, ok := dictString(t, "text"); ok {
			c.Text = s
		}
		if s, ok := dictString(t, "number"); ok {
			c.Number = s
		}
		if s, ok := dictString(t, "formula"); ok {
			c.Formula = strings.TrimPrefix(s, "=")
		}
		if s, ok := dictString(t, "cached"); ok {
			c.Cached = s
		}
		if s, ok := dictString(t, "format"); ok {
			c.Format = s
		}
		if n, ok := dictInt(t, "colspan"); ok {
			c.ColSpan = n
		}
		if n, ok := dictInt(t, "rowspan"); ok {
			c.RowSpan = n
		}
		return c
	}
	return sdk.SheetCell{Text: cellText(v)}
}

// bookFromValue sheets=[{name, rows, ...}] → SheetBook。
func bookFromValue(v starlark.Value) (sdk.SheetBook, error) {
	l, ok := v.(*starlark.List)
	if !ok {
		return sdk.SheetBook{}, fmt.Errorf("sheets 应为列表")
	}
	book := sdk.SheetBook{}
	for i := 0; i < l.Len(); i++ {
		d, ok := l.Index(i).(*starlark.Dict)
		if !ok {
			return sdk.SheetBook{}, fmt.Errorf("第 %d 张表应为 dict", i+1)
		}
		name, _ := dictString(d, "name")
		if name == "" {
			name = fmt.Sprintf("Sheet%d", i+1)
		}
		rowsV, _, _ := d.Get(starlark.String("rows"))
		if rowsV == nil {
			return sdk.SheetBook{}, fmt.Errorf("第 %d 张表缺 rows", i+1)
		}
		sd, err := sheetFromRows(name, rowsV)
		if err != nil {
			return sdk.SheetBook{}, err
		}
		if fv, _, _ := d.Get(starlark.String("freeze_row")); fv != nil {
			if n, ok := fv.(starlark.Int); ok {
				if i64, ok := n.Int64(); ok {
					sd.FreezeRow = int(i64)
				}
			}
		}
		if fv, _, _ := d.Get(starlark.String("freeze_col")); fv != nil {
			if n, ok := fv.(starlark.Int); ok {
				if i64, ok := n.Int64(); ok {
					sd.FreezeCol = int(i64)
				}
			}
		}
		if fv, _, _ := d.Get(starlark.String("auto_filter")); fv != nil {
			if b, ok := fv.(starlark.Bool); ok {
				sd.AutoFilter = bool(b)
			}
		}
		book.Sheets = append(book.Sheets, sd)
	}
	if len(book.Sheets) == 0 {
		return sdk.SheetBook{}, fmt.Errorf("sheets 为空")
	}
	return book, nil
}

func dictString(d *starlark.Dict, key string) (string, bool) {
	v, _, _ := d.Get(starlark.String(key))
	if v == nil {
		return "", false
	}
	s, ok := starlark.AsString(v)
	return s, ok
}

func dictInt(d *starlark.Dict, key string) (int, bool) {
	v, _, _ := d.Get(starlark.String(key))
	if v == nil {
		return 0, false
	}
	n, ok := v.(starlark.Int)
	if !ok {
		return 0, false
	}
	i64, ok := n.Int64()
	return int(i64), ok
}
