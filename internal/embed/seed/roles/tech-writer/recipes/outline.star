# 提纲生成:把素材段落归到「背景 / 要点 / 下一步」三桶,输出可写的骨架。
# 这是**编排样例**:归类只是启发式,写的时候仍要按读者重新判断。
#
# 顶层不许 for(Starlark 的执行期规则),所以收集逻辑放在 bucketize() 里。

def bucketize(notes):
    buckets = {"背景": [], "要点": [], "下一步": []}
    for line in notes.split("\n"):
        for tag in buckets:
            if line.startswith(tag + ":"):
                buckets[tag].append(line.split(":", 1)[1].strip())
                break
    return buckets

def main():
    notes = "背景:上次升级后报错变多\n要点:日志里有重复告警\n下一步:补一条去重规则"
    buckets = bucketize(notes)
    return {
        "outline": buckets,
        "shape": "见 templates/稿纸.md:一句话结论 → 背景 → 正文 → 下一步",
        "empty": [k for k in buckets if len(buckets[k]) == 0],
    }

result = main()
