# 纪要整理:把一段原始记录按议题切块,输出「结论 / 依据 / 行动项」骨架。
# 用法:把记录贴进 note 参数(或先 file_read 读进来),拿到骨架后由模型补内容。
# 这是**编排样例**:真正的内容判断仍由模型做,配方只保证结构不漏项。
#
# 顶层不许 for(Starlark 执行期规则):切块放在 split_topics() 里。

def split_topics(note):
    blocks = []
    for seg in note.split("议题:"):
        seg = seg.strip()
        if seg == "":
            continue
        blocks.append({
            "议题": seg.split("结论:")[0].strip(),
            "结论": seg.split("结论:")[1].split("依据:")[0].strip() if "结论:" in seg else "待定",
        })
    return blocks

def main():
    note = "议题:预算调整 结论:维持 依据:财务口径 行动项:小王 出表 本周五"
    return {
        "count": len(split_topics(note)),
        "blocks": split_topics(note),
        "reminder": "行动项必须带 负责人/交付物/截止日;没有结论的议题写「待定」,不要编",
    }

result = main()
