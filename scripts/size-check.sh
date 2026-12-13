#!/bin/bash
# 体积门(单一事实源:阈值只在本脚本;CI 与本地共用)。E-C 治理件。
#
# 背景(阈值沿革):
#   2026-09-11 首轮重定基(见 DESIGN §14.1「G 组剩余项评测分析」E-C):旧门「<40MB」已在
#   4/5 目标失败(darwin/amd64 43.47、windows/amd64 43.63、linux/amd64 42.38、darwin/arm64
#   40.59 MiB)→ 按实测定为 **二进制 ≤46 MiB / gz 产物 ≤30 MiB**。
#   2026-09-12 二轮重定基(首个 Release 前的 CI 复跑实证):46/30 再次被突破 ——
#     darwin/amd64  46.14 bin(embed 21.81 / 基线 24.33)gz 30.30  FAIL(gz)
#     darwin/arm64  43.10(21.62 / 21.47)28.05  OK
#     linux/amd64   44.99(21.75 / 23.24)29.69  OK
#     linux/arm64   41.31(21.00 / 20.31)26.72  OK
#     windows/amd64 46.28(21.94 / 24.35)gz 30.50  FAIL(gz)
#   归因:基线 19.3–22.3 → 21.0–24.4 MiB(2026-09-11 之后交付的 R10 安全加固与生命周期、
#   M16.7–M16.9 Web 工作台/设置面板/便携数据根、二期五项、M17/M18、host-schedule、
#   MCP 装配与检索代理、docview 资产窗口等),extplugins gz embed 19.6–21.6 → 21.0–21.9 MiB
#   (仍是主体:4 个外部工具插件每个 ~5.4 MiB gz,走 hashicorp/go-plugin → gRPC/protobuf 栈)。
#   决策:再次按实测重定基(**二进制 ≤48 MiB / gz ≤32 MiB**,余量 ~1.5–1.7 MiB);
#   **降体路径未做,登记为体积债**(优先:① extplugins 协议去 gRPC 化 ≈-14 MiB/插件
#   ② extplugins 附包化 ≈-20 MiB 但打破「单一静态二进制」承诺 ③ embed 压缩格式换 xz/zstd
#   纯 Go 解码,预计 -3~5 MiB 但需新增依赖评审)—— 任何一条都比继续抬门正确,
#   只是都在首个 Release 之后再做;新功能若再破门,先执行其一而不是第三次抬门。
#
#   2026-09-18 **三轮重定基(向下,体积债结清)**:执行降体路径 ① —— 外部插件传输层
#   由 hashicorp/go-plugin(整栈拉入 gRPC/protobuf/yamux/hclog)改为**自建 stdio + net/rpc**
#   (见 plugins/host/host-bridge/transport.go;协议方法面不变,传输层版本 1→2)。
#   实测(A/B 同批工具包):带桥 13.39 MiB / gz 5.04 → 4.11 / 1.75(每插件省 9.28 MiB
#   二进制 / 3.29 gz,源于 go-plugin 的 gRPC 栈);宿主本体另省 ~1.5–3 MiB(同栈)。
#   五目标实测:二进制 30.19–33.82 / gz 18.07–20.62(此前 41.31–46.28 / 26.72–30.50),
#   embed 10.81–12.38 MiB(此前 21.0–21.9)。按最差目标(darwin/amd64 33.53·windows/amd64
#   33.82 / gz 20.62)重定基为 **二进制 ≤36 MiB / gz ≤23 MiB**(余量 ~2.2–5.8 MiB)。
#   剩余降体路径:② 附包化 ③ embed 换 zstd。
#
#   2026-10-02 **执行路径 ③**(压缩格式 gzip → zstd,体积债结清):
#   实测同一批产物(darwin-arm64 四件,原始 28.67 MiB):gzip -9 11.53 / zstd CLI -19 9.75 /
#   xz -9 8.60 MiB。选 zstd 不选 xz 的理由不是压缩率,是**解码成本落在每次启动上**:
#   xz 还能再省 ~1.15 MiB,但 28 MiB 单线程 xz 解码约 0.5–1s。
#   压缩侧用仓内 `scripts/zstdpack`(纯 Go 编码器)而不是系统 zstd:五个平台的 CI runner
#   里 macOS/Windows 镜像都不保证装了 `zstd` 命令(Go 编码器比 C 参考实现弱 ~12%,
#   这一条已用实测差额接受)。净效果:embed -0.6~-0.7 MiB/目标、zstd 解码器 +0.85 MiB
#   二进制 ⇒ **windows/amd64 35.22 → 34.88 MiB(gz 21.39 → 20.82)**,
#   门 36/23 不变而余量从 0.78 升到 1.12 MiB(gz 余量 1.61 → 2.18)。
#   顺带把**稳态启动**从「每次全解压再比」改成「按 SHA256SUMS 比磁盘哈希,稳态零解压」
#   (实测 144 ms → 14 ms/op)。
#   2026-10-02 **再瘦身(外部插件合成一个二进制)**:tool-basic / tool-workflow / tool-mcp /
#   tool-subagent 原是**四个**独立二进制,各自静态链一遍运行时 + host-bridge + sdk ——
#   实测四份合计 30.77 MiB,而合成一个 tool-kit 只要 **9.62 MiB**(省 69%;合成的是二进制
#   不是进程,宿主仍按角色逐个起进程,配置文件里的插件 id 一个都没变)。
#   embed 因此 12.2→4.0 MiB,五目标二进制 **35.76 → 26.82 MiB**(gz 21.66 → 12.79)。
#   门随之下调:**30 MiB / gz 15 MiB**(此前 36/23)。理由不是"数字好看了":余量 9 MiB 的门
#   等于**抓不住下一次膨胀**(有人把插件拆回四个二进制,门会一路绿到 36)。
#   新的余量 ~3 MiB,与此前同档(36 时留 2.2~5.8 MiB)。
#   路径 ②(附包化)自此**永久排除**:它打破「单一静态二进制」这个对外承诺,不是省几 MiB 的事。
#   **纪律(2026-12-11 改写,理由见下一条):抬门必须同批登记 ≥1 条可判定的降体路径。**
#   「只许往下调」是口号,守不住(真需要时只会偷用 GAH_SIZE_MAX_* 绕过);「要给降体路径」
#   能当审查项 —— 判据、量法、省多少都写清楚,否则不许抬。
#
#   2026-11-20 **发行矩阵去 linux(只保留 darwin/windows × amd64/arm64)**:
#   用户决定 Linux 整体退出发行矩阵 ⇒ `--all` 从六目标变**四目标**(linux/amd64、linux/arm64
#   不再参与体积门)。阈值不变(仍 30/15 MiB):linux 两侧原本就在余量内,删它们不影响判据。
#
#   2026-12-11 **四轮重定基(向上;收 35/18)**:本批把会话检索从「每轮自扫 jsonl + 8 秒硬预算」
#   换成**内嵌 mnemo 引擎**(任务卡 P4)。体积 spike(overlay 注入探针 /tmp,仓库零落盘;
#   链**真实调用路径** store.Open → retrieve.New → Recall → tier.Parse + 12 包闭包,四目标):
#     full 探针  10.49–11.38 bin / 4.39–4.86 gz
#     只链 modernc.org/sqlite 的对照探针  5.83–6.33 / 2.50–2.78
#     ⇒ 引擎**净增 4.54–5.24 bin / 1.87–2.15 gz**(最差 windows/amd64)。
#   现值最差 29.19/13.76 + 5.24/2.15 − 同批真摘 TUI 2.08/0.71 ⇒ 预测落地
#   **32.35 bin / 15.20 gz** ⇒ 门定 **35 MiB / gz 18 MiB**(余量 2.65/2.80,落在历史档 2.2~5.8)。
#   本批登记的降体路径(判据 → 量法 → 预估):
#     ① **引擎子集裁剪**:若内嵌后单目标 > 34 MiB,先砍非召回主路 —— reflect/entity/deep/
#        docs/digest 不进 gah,只留 store/retrieve/rank/vecmath/vector/project/tier +
#        docs/domain/entity/payload/redact;量法 = 同款 overlay 探针删包重测;预估 ≥1.5 MiB。
#     ② **embed 侧分档装载**:若 gz 逼近 18 MiB,tool-kit.zst 只带当前平台需要的那档;
#        量法 = 本脚本「体积归因」里 embed 明细对比;预估 2~3 MiB gz。
#   若 P4 实测落地突破 35/18:按上面顺序执行降体路径,**不得二次抬门**。
#
# 用法:
#   bash scripts/size-check.sh              # 本平台(darwin/arm64 等)
#   bash scripts/size-check.sh --all        # 发行矩阵四目标(darwin/windows × amd64/arm64;交叉编译,离线可跑)
#   GAH_SIZE_MAX_BIN_MIB=38 GAH_SIZE_MAX_GZ_MIB=19 bash scripts/size-check.sh --all   # 临时收紧/放宽后自测用
set -euo pipefail

# 门的历史(2026-12-11 审查要求写清"抬门与本批增长同批"):
#   30/15 → 35/18 是 **P4(内嵌记忆引擎)那一批**抬的,同批实测 darwin/arm64 27.20→32.20、
#   gz 12.65→14.79(modernc.org/sqlite + retrieve 闭包)。抬门与增长**同一批落地**,
#   不存在"门先松了 5 MiB、增长还没来"的窗口;剩余余量(amd64 34.66/16.11)只剩 ~0.3 MiB,
#   下一批若要再长体积,必须先执行登记的降体路径(engine 子集裁剪 / embed 分层加载)。
#   2026-12-13 **未抬门,按登记路径降体**（发版 CI 首次在 amd64 上量出破门）:
#     darwin/amd64 36.45 / windows/amd64 36.56 > 35。做的是「embed 分档」的同类动作 ——
#     **session_search 回宿主**：它此前由 extplugins/tool-kit 提供,而那个外部二进制为此把
#     整个内嵌记忆引擎（modernc sqlite + 召回闭包）又链了一遍;宿主本来就链了同一套（内嵌双轨）。
#     实测 embed 5.86 → 4.04 MiB,四目标全部回门内（amd64 34.63/34.74,gz 16.02/16.14）。
#     余量仍薄（win/amd64 只剩 0.26 MiB）:下次再长体积先看 embed 归因,别抬门。
MAX_BIN_MIB="${GAH_SIZE_MAX_BIN_MIB:-35}"
MAX_GZ_MIB="${GAH_SIZE_MAX_GZ_MIB:-18}"
ALL=0
[ "${1:-}" = "--all" ] && ALL=1

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

TARGETS="$(go env GOOS)/$(go env GOARCH)"
[ "$ALL" -eq 1 ] && TARGETS="darwin/amd64 darwin/arm64 windows/amd64 windows/arm64"

MINOR="$(git describe --tags 2>/dev/null || echo dev)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

filesize() { wc -c <"$1" | tr -d ' '; }
mib() { awk -v b="$1" 'BEGIN{printf "%.2f", b/1048576}'; }

echo "体积门:二进制 ≤ ${MAX_BIN_MIB} MiB / 下载产物(gz) ≤ ${MAX_GZ_MIB} MiB;版本=$MINOR"
printf "%-16s %10s %10s %10s %10s %8s\n" "目标" "二进制MiB" "embedMiB" "基线MiB" "gzMiB" "判定"
fail=0
for t in $TARGETS; do
  os="${t%/*}"; arch="${t#*/}"
  bin="$TMP/gah-${os}-${arch}"
  GOOS="$os" GOARCH="$arch" CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$MINOR" -o "$bin" ./cmd/gah
  bsize=$(filesize "$bin")
  embed=0
  if [ -d "internal/embed/extplugins/${os}-${arch}" ]; then
    embed=$(du -sk "internal/embed/extplugins/${os}-${arch}" | awk '{print $1*1024}')
  fi
  gzip -9 -c "$bin" > "$bin.gz"
  gz=$(filesize "$bin.gz")
  bmib=$(mib "$bsize"); gzmib=$(mib "$gz"); emib=$(mib "$embed")
  basemib=$(awk -v a="$bsize" -v b="$embed" 'BEGIN{printf "%.2f",(a-b)/1048576}')
  verdict="OK"
  awk -v a="$bmib" -v b="$MAX_BIN_MIB" 'BEGIN{exit !(a>b)}' && { verdict="FAIL(bin)"; fail=1; }
  awk -v a="$gzmib" -v b="$MAX_GZ_MIB" 'BEGIN{exit !(a>b)}' && { verdict="FAIL(gz)"; fail=1; }
  printf "%-16s %10s %10s %10s %10s %8s\n" "$t" "$bmib" "$emib" "$basemib" "$gzmib" "$verdict"
done

echo
echo "--- 体积归因(本平台 embed 明细 TOP;增长先看这里) ---"
host_os="$(go env GOOS)"; host_arch="$(go env GOARCH)"
if [ -d "internal/embed/extplugins/${host_os}-${host_arch}" ]; then
  du -h "internal/embed/extplugins/${host_os}-${host_arch}"/* | sort -h | tail -6
else
  echo "(本平台无 embed 目录)"
fi
echo "提示:归因项固定为「基线依赖」与「extplugins 外部插件(每件 ~2.5–4 MiB gz,2026-09-18 起走"
echo "      自建 stdio + net/rpc,不再拉 gRPC/protobuf 栈)」;剩余降体路径(附包化 / xz 压缩)"
echo "      见本脚本头部注释,不在 CI 自动执行。"

if [ "$fail" -ne 0 ]; then
  echo "体积门失败:超出阈值(调阈值须同步 DESIGN §14.1 交付门行并说明归因)" >&2
  exit 1
fi
echo "体积门通过。"
