# 变更自检:扫工作区里的待办标记与调试残留,给出去重后的清单。
# 这是**编排样例**:扫描是机械的,判断哪些必须修仍由模型按上下文决定。
#
# 为什么全塞进 main():Starlark 不允许**顶层** for/while(执行期会报
# "for loop not within a function"),而这套脚本要靠循环做去重。

def main():
    hits = file_grep(pattern="TODO|FIXME|XXX")
    text = hits if type(hits) == "string" else str(hits)

    seen = {}
    uniq = []
    for raw in text.split("\n"):
        line = raw.strip()
        if line == "" or line in seen:
            continue
        seen[line] = 1
        uniq.append(line)

    return {
        "count": len(uniq),
        "items": uniq[:50],
        "note": "清单只是线索:先判断哪条与本次变更有关,再决定修不修",
    }

result = main()
