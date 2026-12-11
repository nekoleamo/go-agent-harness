# 两表对位比较:读两份 CSV(工作区路径),同一主键的数值差自动算出来。
# 这是**编排样例**:不发明口径,只把"按主键对位 + 算差额 + 标出只在一边的键"做完。
# 参数:path_a / path_b 由调用方替换成真实文件(工作区内;模板见 templates/汇总表.csv)。
#
# 顶层不许 for(Starlark 执行期规则):解析/对位/比较都放进函数,只有 result = main() 在顶层。

def rows(text):
    out = []
    lines = text.strip().split("\n")
    head = lines[0].split(",")
    for line in lines[1:]:
        cells = line.split(",")
        item = {}
        for i, h in enumerate(head):
            item[h] = cells[i] if i < len(cells) else ""
        out.append(item)
    return out

def num_of(v):
    # 空/非数字一律当"缺",不猜 0 —— 猜 0 会把"没填"算成"零差额"
    if v == "":
        return None
    return float(v)

def compare(a, b, key, num):
    ma = {}
    for r in a:
        ma[r[key]] = r
    mb = {}
    for r in b:
        mb[r[key]] = r

    diffs = []
    for k in ma:
        if k not in mb:
            diffs.append({"项目": k, "状态": "只在 A"})
            continue
        got_a = num_of(ma[k].get(num, ""))
        got_b = num_of(mb[k].get(num, ""))
        diff = None if (got_a == None or got_b == None) else got_a - got_b
        diffs.append({"项目": k, "A": ma[k].get(num, ""), "B": mb[k].get(num, ""), "差额": diff})
    for k in mb:
        if k not in ma:
            diffs.append({"项目": k, "状态": "只在 B"})
    return diffs

def main():
    path_a = "a.csv"
    path_b = "b.csv"
    diffs = compare(rows(file_read(path=path_a)), rows(file_read(path=path_b)), "项目", "本期")
    return {"rows": len(diffs), "diffs": diffs}

result = main()
