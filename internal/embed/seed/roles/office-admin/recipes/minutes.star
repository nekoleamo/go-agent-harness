# 纪要整理:把一段原始记录按议题切块,输出「议题 / 结论 / 依据 / 行动项」骨架。
# 输入口径(与 skills/meeting-minutes 的示例一致):
#   - 一段/一行一件事(不按时间流水切);
#   - 行内可带「结论: / 依据: / 行动项:」标记,带就填进对应栏,不带就留空交给模型补;
#   - 整段用「议题:」分隔时按它切,**第一个标记之前的抬头不算议题**。
# 这是**编排样例**:真正的内容判断仍由模型做,配方只保证结构不漏项。
#
# 顶层不许 for(Starlark 执行期规则):切块放在 split_topics() 里。

TAGS = ["结论:", "依据:", "行动项:"]

# field 取某个标记之后、到下一个标记或行尾的内容;标记缺失给空串(不猜内容)。
def field(line, tag):
    if tag not in line:
        return ""
    rest = line.split(tag)[1]
    for other in TAGS:
        if other != tag and other in rest:
            rest = rest.split(other)[0]
    return rest.strip()

def split_topics(note):
    if "议题:" in note:
        # [0] 是第一个「议题:」之前的抬头(标题/参会人):不跳过它就会凭空多出一个议题。
        segs = note.split("议题:")[1:]
    else:
        # 自然记录(SKILL.md 的示例就是这种):一行一个议题,三栏留空由模型补。
        segs = note.split("\n")
    blocks = []
    for seg in segs:
        seg = seg.strip()
        if seg == "":
            continue
        blocks.append({
            "议题": seg.split("结论:")[0].strip(),
            "结论": field(seg, "结论:") or "待定",
            "依据": field(seg, "依据:"),
            "行动项": field(seg, "行动项:"),
        })
    return blocks

def main():
    note = "预算调整,财务说本期维持不变,小王出表,周五前\n下季度排班还没定,等李姐确认"
    blocks = split_topics(note)
    return {
        "count": len(blocks),
        "blocks": blocks,
        "reminder": "结论/依据/行动项空的由模型按记录补;行动项必须带 负责人/交付物/截止日;没有结论写「待定」,不要编",
    }

result = main()
