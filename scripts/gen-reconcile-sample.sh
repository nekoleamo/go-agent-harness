#!/bin/bash
# gen-reconcile-sample:生成**脱敏**对账样本(两张 xlsx + 已知差异集),供人工验收/演示。
#
# 为什么用 Go 测试而不是提交两个 xlsx:
#   - 样本由代码确定性生成,谁都能重放(仓库里不放来路不明的业务文件);
#   - 生成的就是**我们自己的写出子集**产出的文件 —— 顺手验证了写侧;
#   - 期望差异集与样本同源,不会出现"样本换了、期望没换"。
#
# 用法:bash scripts/gen-reconcile-sample.sh [输出目录(默认 /tmp/gah-reconcile-sample)]
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
OUT="${1:-/tmp/gah-reconcile-sample}"
mkdir -p "$OUT"
echo "==> 生成脱敏对账样本 → $OUT"
cd "$ROOT"
GAH_SAMPLE_OUT="$OUT" go test ./tests -run TestReconcileGenerate -count=1 -v | tail -5
echo
echo "接下来可以手工验:"
echo "  1) 用 Excel 打开 $OUT/本期.xlsx 与 上期.xlsx 看两张表;"
echo "  2) 跑配方(需要 gah 会话):workflow 工具执行 seed/roles/finance/recipes/tie-out.star,"
echo "     把 path_a/path_b/path_out 换成上面的绝对路径;"
echo "  3) 差异表应与 $OUT/期望差异.txt 一致(收入 34.5 / 广告只在一边 / 差旅只在一边 / 成本不出现)。"
echo "  4) 自动比对:GAH_E2E_RECONCILE=1 go test ./tests -run TestReconcileRecipe -v"
