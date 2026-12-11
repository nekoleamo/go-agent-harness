# 对账三步(财务领域包,P3-3f):
#   1) 读两张表(本期 / 上期,第一行是表头,首列是项目);
#   2) 按项目对位(内连接)+ 只在一边的项目(差集);
#   3) 算差额并写成一张差异表(差额为 0 的行不写进去 —— 对账只看不一样的地方)。
#
# 为什么把算数放在配方里而不是让模型读两屏文本手算:一分钱的误差就白做一遍。
# 注意:Starlark 不允许顶层 for/if(只能在函数里),所以主体写在 reconcile() 里再调用。

path_a = "本期.xlsx"
path_b = "上期.xlsx"
path_out = "差异.xlsx"
sheet_name = ""

num_col_a = 1
num_col_b = 1

def num(s):
    # 空/非数字一律当"缺"(返回 None),不猜 0 —— 猜 0 会把"没填"算成"零差额"
    t = s.replace(",", "").replace("%", "").strip()
    if t == "":
        return None
    return float(t)

def fmt(v):
    if v == None:
        return ""
    if v == int(v):
        return str(int(v))
    return str(v)

def reconcile():
    a = sheet_read(path_a, sheet=sheet_name)
    b = sheet_read(path_b, sheet=sheet_name)
    rows_a = a["cells"][1:]  # 第一行是表头
    rows_b = b["cells"][1:]

    joined = sheet_join(rows_a, rows_b, key=0)
    width_a = len(rows_a[0]) if len(rows_a) > 0 else 1

    diff_rows = []
    same = 0
    for r in joined:
        left = num(r[num_col_a])
        right = num(r[width_a + num_col_b - 1])
        if left == None or right == None:
            diff_rows.append([r[0], fmt(left), fmt(right), "缺值"])
            continue
        d = left - right
        if d == 0:
            same += 1
            continue
        diff_rows.append([r[0], fmt(left), fmt(right), fmt(d)])

    orphan = sheet_diff(rows_a, rows_b)
    for o in orphan:
        diff_rows.append([o[0], "只在" + o[1], "", "缺行"])

    out_rows = [["项目", "本期", "上期", "差额"]] + diff_rows
    sheet_write(path_out, sheets=[{
        "name": "差异",
        "rows": out_rows,
        "freeze_row": 1,
        "auto_filter": True,
    }], overwrite=True)
    return {"out": path_out, "diff_rows": len(diff_rows), "same_rows": same, "orphan_rows": len(orphan)}

result = reconcile()
