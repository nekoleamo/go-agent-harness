# 变更自检:扫工作区里的待办标记与调试残留,给出去重后的清单。
# 这是**编排样例**:扫描是机械的,判断哪些必须修仍由模型按上下文决定。

hits = file_grep(pattern="TODO|FIXME|XXX")

lines = []
text = hits if type(hits) == "string" else str(hits)
for line in text.split("\n"):
    line = line.strip()
    if line != "":
        lines.append(line)

seen = {}
uniq = []
for line in lines:
    if line in seen:
        continue
    seen[line] = 1
    uniq.append(line)

result = {
    "count": len(uniq),
    "items": uniq[:50],
    "note": "清单只是线索:先判断哪条与本次变更有关,再决定修不修",
}
