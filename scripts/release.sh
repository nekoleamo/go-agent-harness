#!/usr/bin/env bash
# 发布编排层(单一入口):preflight → wait → tag → watch → verify → mirror → endpoint
#
# 为什么需要它(2026-10-04 v0.5.0 → v0.5.1 → v0.5.2 连发三版、两版带 P0 的直接教训):
#   ① **tag 之前没有等 master 的 CI**。v0.5.0 与 v0.5.1 都是在「本地全绿」后**约一分钟**
#      就打了 tag,而那两版的 CI 都是红的 —— 且 v0.5.0 的缺陷**已进产物**。
#      `wait` 这一步就是为它存在的,也是整个脚本里性价比最高的一条。
#   ② **本地的「绿」可能跑的是旧产物**。布局护栏跑的是 `web/dist` 而不是源码;dist 陈旧时
#      「绿」是上一版代码的绿。`preflight` 里那一步就是为它存在的。
#
# 形态:**分阶段 + 红灯即停**,不是「一键全做」。发布是唯一做错了就公开出去、且难以撤回的事;
# 每个阶段能单独跑(事故复盘时常常只跑其中一段),任何一步红就停在那,不带未核验的状态往前走
# —— 这正是镜像链路那两道护栏已经证明有效的形态。
#
# 本层**不发明逻辑**:所有实质能力都已存在(gate.sh / coverage-check.sh / size-check.sh /
# desktopman verify-release / mirror-gitee.sh / sync-gitee.sh),这里只做**顺序、门、停**。
# 出现新的构建/校验逻辑就意味着第二份事实源,而本项目吃过两次亏(gate.sh 之前的三步只活在
# 开发者习惯里;assert_arch 两份实现会漂)。
#
# 2026-10-30:Tauri 链已删,桌面产物口径全部换到 Go+Wails 链
# （`desktop-latest.json` + `desktopman verify-release`,不再有 latest.json / verify-release.mjs）。
#
# 用法:
#   bash scripts/release.sh preflight          # tag 之前的本地闸(不联网)
#   bash scripts/release.sh wait               # 等 master 的 CI 全部 job 绿
#   bash scripts/release.sh tag v0.6.0 --yes    # 打 tag 并推(默认只打印将执行的命令)
#   bash scripts/release.sh watch v0.6.0       # 盯 release-cli + release-desktop 到终态
#   bash scripts/release.sh verify v0.6.0      # 产物校验门(下载 Release 产物 + 逐平台验签)
#   bash scripts/release.sh mirror v0.6.0 --mirror      # Gitee 镜像(需 env 的 GITEE_TOKEN)
#   bash scripts/release.sh verify-mirror v0.6.0 --dir /tmp/rel   # 只做逐字节核对(**只读**,不需 token)
#   bash scripts/release.sh endpoint v0.6.0    # 回查壳的第一顺位端点
#   bash scripts/release.sh finish v0.6.0      # **终局闸(只读)**:产物门 + 第一顺位端点都对齐才算发完
#   bash scripts/release.sh all v0.6.0 --yes --mirror   # **一条命令走完全部**(结尾含终局闸)
#
#   all 的两个必选旗标(2026-10-10 起):--mirror(国内镜像,推荐)/ --skip-mirror(明知不做才写)。
#   此前 --mirror 可省,省了只打印一行「跳过」—— 而 Gitee 正是 updater 的**第一顺位端点**,
#   于是「发版成功」与「国内用户能看到新版」是两件事,后者没人判。真踩过:v0.6.1 打 tag、
#   GitHub 全绿,而 Gitee 表还停在 0.6.0,用户在应用里「检查更新」找不到新版。
#   bash scripts/release.sh preflight --fast   # 跳过重活(交叉编译/desktop),只跑快的
#
# 环境:
#   GAH_RELEASE_TIMEOUT   wait/watch 的超时秒数(缺省 1800;超时按**红**处理,不是继续等)
#   GAH_GITHUB_REPO       缺省 nekoleamo/go-agent-harness
#   GITEE_REPO            缺省 null_593_5354/go-agent-harness(与 mirror-gitee.sh 同口径)
#   GH_PROXY              mirror 拉产物的候选前缀(空格分隔;none/direct = 直连)。
#                         缺省 https://gh-proxy.com/。
#   GITEE_TOKEN           mirror 阶段**只认 env**。本脚本**不读任何 secrets 文件** ——
#                         凭据引入留在仓库外(`~/.pi/agent/local/gitee-release.sh` 只做这一件事)
#
# 明确不做(红线,见方案 §5):不自动删 tag;镜像失败**不自动重试**(重试 = 「先删后传」,
# 半途失败会留下缺件);不提供 `--force`(有例外就手工跑叶子脚本 —— 它们本来就能单独跑)。
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

GH_REPO="${GAH_GITHUB_REPO:-nekoleamo/go-agent-harness}"
GITEE_REPO="${GITEE_REPO:-null_593_5354/go-agent-harness}"
TIMEOUT="${GAH_RELEASE_TIMEOUT:-1800}"

# ci.yml 的 job。**逐个判绿**而不是「workflow 结束」—— 后者在有 job 被 skip 时也会是绿的。
# 2026-10-30:desktop-shell / desktop-shell-macos(Rust 侧)已随旧链删除,
# 桌面壳的编译/测试门并进了 test(macOS)/ test-windows 的 go vet + go test + 构建冒烟步骤。
# 2026-11-20:linux 退出发行矩阵,主测试 job 从 ubuntu 换 macOS 且 test-macos 并入其中 ——
# 清单里删掉 test-macos(不删的话 wait 会一直等一个**永远不会出现**的 job 直到超时)。
# 2026-11-09:新增 test-windows-arm64(arm64 产物真跑,已是硬门)—— 新加 job 必须同步进这份
# 清单,否则 wait 会"跳过它也算绿":发版前最该判的恰恰是那一档。
CI_JOBS=(test test-windows test-windows-arm64)
RELEASE_WORKFLOWS=(release-cli release-desktop)

# 先取子命令并 shift —— **再**扫旗标/位置参数。
# (顺序反了的话子命令会被当成位置参数,报「多余的位置参数」——第一版就栽在这。)
# usage 只打**文件开头**那段用法注释。
# 早先是 `grep '^#' "$0"`,会把正文里所有 column-0 的注释一并倒出来 —— 包括每个阶段的
# `# ──── xxx ────` 分节符。于是「用法」随脚本体量一起变长(加个 verify-mirror 就从 69 行
# 涨到 97 行),而其中大半是内部施工注释,对看用法的人是噪音。
usage() { awk 'NR>1 && /^#/ { sub(/^# ?/, ""); print; next } NR>1 { exit }' "$0"; }

sub="${1:-}"
# -h/--help 要在「取子命令」之后、「无参检查」之前接住。
# 原先只把它当旗标处理 ⇒ 作为**首个**参数时会被 sub 吃掉,落到未知子命令的死路上
# (只有 `release.sh tag --help` 这种「后面才有 --help」的形式能用);无参数时靠空 sub 打用法。
case "$sub" in -h|--help) usage; exit 0 ;; esac
if [ -z "$sub" ]; then usage; exit 0; fi
shift || true

FAST=0; YES=0; MIRROR=0; SKIP_VERIFY=0; VERIFY_ALL=0; SKIP_MIRROR=0
MIRROR_DIR="" # verify-mirror 的 --dir:本地产物目录(与 GAH_MIRROR_DIR 同义,显式的优先)
TAG=""; ARGS=()
# 旗标统一在这里解析(2026-10-30 起没有例外):旧 verify 阶段整行原样转发给
# `verify-release.mjs`,那层已经随 Tauri 链删除,验签改由 desktopman 承担 ——
# 编排层不再冻结任何叶子 CLI 契约,也就不需要「猜哪些旗标带值」的转发。
# 用 while+shift 而不是 for:--dir 要**带值**,for 里的 "$@" 无法消费下一个参数。
while [ $# -gt 0 ]; do
  a="$1"
  case "$a" in
    --fast) FAST=1 ;;
    --yes) YES=1 ;;
    --mirror) MIRROR=1 ;;
    --skip-mirror) SKIP_MIRROR=1 ;; # 明知不做 Gitee 镜像才写;终局闸会打一段后果说明
    --skip-artifacts) SKIP_VERIFY=1 ;;
    --all) VERIFY_ALL=1 ;; # 兼容旧写法:新实现本来就逐平台全验,值不起作用
    --dir)
      shift
      [ $# -gt 0 ] || { echo "--dir 需要目录参数" >&2; exit 2; }
      MIRROR_DIR="$1"
      ;;
    -h|--help) usage; exit 0 ;;
    --*) echo "未知旗标:$a(--help 看用法)" >&2; exit 2 ;;
    *) ARGS+=("$a") ;;
  esac
  shift
done
[ "${#ARGS[@]}" -le 1 ] || { echo "多余的位置参数:${ARGS[*]:1}" >&2; exit 2; }
if [ "${#ARGS[@]}" -ge 1 ]; then TAG="${ARGS[0]}"; fi

# —— 输出小工具(不用颜色:日志会被 CI 抓走,转义序列只会更难读)——
say()  { printf '%s\n' "$*"; }
step() { say ""; say "== $* =="; }
die()  { say ""; say "!! $* " >&2; exit 1; }

# need_cmd 缺依赖 ⇒ **显式拒绝**,不静默跳过。
# 为什么:静默跳过会让发版链「看起来跑完了」,而某一步其实没做 —— 那比红更危险。
need_cmd() {
  command -v "$1" >/dev/null 2>&1 || die "缺 $1 —— 这一阶段做不了。装它,或先用其它子命令(缺依赖不静默跳过)"
}

need_repo_scripts() {
  [ -d "$REPO_ROOT/scripts" ] || die "找不到仓库:$REPO_ROOT"
}

ver_of() { echo "${1#v}"; }

# file_mtime / newest_mtime / oldest_mtime:跨 BSD(macOS)与 GNU(Linux)的 mtime 取值。
# 不用 `-newer` 做判据是因为它在两边语义一致但错误信息更难读;这里显式取秒数。
# 2026-12-25：**GNU 语法在前**。GNU 的 `stat -f` 是 --file-system，`%m` 会被当成第一个
# 文件名：rc=1 但真实文件仍打 6 行文件系统信息到 stdout → 命令替换捕获乱码，m 非数字，
# 新鲜度门在 Linux 恒 die（该类第三次复发）。BSD 对 `-c` 干净报错 rc=1 才回退 `-f %m`，
# 两端均单文件语义、无跨行输出。
file_mtime() {
  stat -c %Y "$1" 2>/dev/null || stat -f %m "$1" 2>/dev/null || echo 0
}
newest_mtime() {
  # 逐文件用 file_mtime（跨 BSD/GNU，GNU 语法在前）：xargs stat -f 在 GNU 上输出乱码/空，
  # 而空串被 `|| echo 0` 改成 0 → 新鲜度门恒真放行。与 oldest_mtime 同构，无管道无 SIGPIPE。
  local max="" m f
  while IFS= read -r -d '' f; do
    m="$(file_mtime "$f")"
    [ -n "$max" ] && [ "$m" -le "$max" ] || max="$m"
  done < <(find "$1" -type f -print0 2>/dev/null)
  echo "${max:-0}"
}
# oldest_mtime <dir>:目录内最旧文件的 mtime(秒);空目录回 0。
# 外部插件产物跨四个平台目录取**最旧**那份 —— 只有全部重生成过才算新鲜。
# 逐文件用 file_mtime 而不是 xargs stat -f:后者在 GNU 上直接失败(静默成空串)。
oldest_mtime() {
  local min="" m f
  while IFS= read -r -d '' f; do
    m="$(file_mtime "$f")"
    [ -n "$min" ] && [ "$m" -ge "$min" ] || min="$m"
  done < <(find "$1" -type f -print0 2>/dev/null)
  echo "${min:-0}"
}

# gh_run_field <run> <field>:查 run 的单个字段,瞬时空结果重试。
# 2026-10-30 发 v0.8.0 时两次假红实测:run 刚落 completed 的那几十秒里,
# `gh run view --json jobs` / `--json conclusion` 会偶发回空或直接失败,
# 而紧接着重跑同一条命令就正常。一次 API 抖动不等于「CI / workflow 红了」——
# 这条门的职责是拦真红;把抖动记成红会逼人去手工判断,也教人不再相信这道门。
gh_run_field() {
  local run="$1" field="$2" v="" i
  for i in 1 2 3 4 5; do
    v="$(gh run view "$run" --repo "$GH_REPO" --json "$field" -q ".$field" 2>/dev/null || true)"
    [ -n "$v" ] && { printf '%s' "$v"; return 0; }
    sleep 5
  done
  printf 'unknown'
}

# ───────────────────────────── 共用判据 ─────────────────────────────
# worktree_dirty 打出一份「该拦发版」的脏项(已过滤 wf 台账目录),无脏项则无输出。
#
# preflight 与 do_tag **必须共用这一份口径**(2026-12-14 审查:do_tag 原先仍用裸 `git status
# --porcelain`,于是 `todo-state.json` 按设计入库 + 每轮被 wf-run 改写 ⇒ `release.sh all`
# 会在 preflight 绿后卡在 tag 前,报的也是最容易误解的「工作树不干净」)。
#
# 只豁免 `.pi/wf/` 下的台账目录(TODO.json/LATEST.json/todo-state.json 等,由 wf-run 每轮写);
# `.pi/wf.json` **不豁免**(入库的项目配置,写它的是 wf-sync --apply,改了忘提交就该拦)。
# 改名行必须**新旧路径都在台账目录**才豁免:只看 `$2`(旧路径)的话
# `R  .pi/wf/a -> docs/a.md` 这种真源码改动会被整行滤掉。
# 边界:带空格路径在非 `-z` 输出里会被引号包住,`$NF` 分词会错。本仓无空格路径,
# 若将来出现,这条应改成 `git status --porcelain -z` 逐条解析。
worktree_dirty() {
  git status --porcelain | awk '$2 ~ /^\.pi\/wf\// && $NF ~ /^\.pi\/wf\// { next } { print }'
}

# worktree_exempted 打印**被豁免**的台账脏项(与 worktree_dirty 互补)。
worktree_exempted() {
  git status --porcelain | awk '$2 ~ /^\.pi\/wf\// && $NF ~ /^\.pi\/wf\// { print }'
}

# note_exempted 豁免命中时留一行痕迹(只提示,不拦)。
#
# 为什么不能静默丢掉:`.gitignore` 的约定是「wf-run 收尾会自动 stage,提交时带上」——
# 全靠人记。不提示的话,tag 出去那份树里的 todo-state.json 可能落后若干轮人工裁决,
# 而 changelog 与 Release 正文对此一字不提(2026-12-14 审查)。
# 一律用 if,不用 `[ … ] && say`:本脚本是 `set -euo pipefail`(L52),而**函数末条命令**返回
# 非 0 时,调用它就成了「一个失败的简单命令」⇒ 脚本直接退出。实测(macOS 自带 bash 3.2.57):
# 函数体只有 `[ 1 -gt 5 ] && echo hi` 时,调完脚本立即退出(rc=1),后续脏判据与 die 都跑不到。
# 为什么容易试不出来:同一个列表写在**顶层**时不触发(AND-OR list 被 set -e 豁免),
# 写进函数末条才致命 —— 两种位置的语义不同。if 写法恒返 0,与调用点无关。
note_exempted() {
  local n
  n="$(worktree_exempted | wc -l | tr -d ' ')"
  if [ "${n:-0}" -gt 0 ]; then
    say "    提示:.pi/wf/ 台账有 $n 项改动未提交 —— 不拦发版,但**不会随本次 tag 发布**"
    say "          (若里面有人工裁决要随版:git add .pi/wf/ 后重跑;wf-run 收尾会自动 stage)"
  fi
}

# ───────────────────────────── preflight ─────────────────────────────
# tag 之前的本地闸。这一步拦的是「本地绿是假的 / 本地没绿」。
preflight() {
  step "preflight · 工作树与产物新鲜度"
  # 脏判据:与 do_tag 共用 worktree_dirty(豁免 wf 台账目录,理由见该函数头注释)
  local dirty
  dirty="$(worktree_dirty)"
  note_exempted
  if [ -n "$dirty" ]; then
    printf '%s\n' "$dirty" | sed 's/^/    /'
    die "工作树不干净。发行要求干净工作树(goreleaser 的 before hooks 会重建入库产物,脏树直接失败)"
  fi
  # web/dist 与 web-src 的新鲜度 —— v0.5.0 的 P0 就是躲在这里。
  #
  # 布局护栏与 go:embed 跑的都是 `web/dist`;若它比源码旧,本地「绿」指的是**上一版代码**的绿。
  # 判据用 mtime(最便宜且够用):源码里最新的一个文件 vs 产物入口的 mtime。
  [ -f web/dist/index.html ] || die "缺 web/dist/index.html —— 先跑:bash scripts/gen-web.sh"
  local src_mtime dist_mtime
  src_mtime="$(newest_mtime web-src/src)"
  dist_mtime="$(file_mtime web/dist/index.html)"
  say "    web/dist=$dist_mtime  web-src/src 最新=$src_mtime"
  [ "$dist_mtime" -ge "$src_mtime" ] || die "web/dist 比 web-src/src 旧 ——
  本地护栏跑的是**上一版代码**的产物(v0.5.0 的 P0 正是这样溜过去的)。先跑:bash scripts/gen-web.sh"

  # 外部插件产物(go:embed internal/embed/extplugins/<平台>)的新鲜度 —— 与上面 web/dist 同构的
  # 一类「本地绿是假的」:goreleaser/CI 每次 gen-extplugins.sh 重生成,而 release.sh 从不重生成。
  # 产物陈旧时,本地体积门(size-check.sh 直接 go build)与 tests/external_test.go(读 embed 里的
  # 这份)量到的都是**上一版插件**。判据 = 产物最旧 mtime vs tool-kit 实际链接的源码里最新 mtime;
  # 源码集用 go list -deps 现取,省掉一张会漂移的手写目录表。
  local ext_bin_mtime ext_src_mtime m p ext_src_list
  ext_bin_mtime="$(oldest_mtime internal/embed/extplugins)"
  ext_src_mtime=0
  # 批 3（2026-12-25）：go list 失败/产不出源码集时不能静默放行（旧版 ext_src_mtime 恒 0
  # → `[ ext_bin_mtime -ge 0 ]` 恒真，陈旧产物照样过门）；先收进变量、空则 die。
  # 不能 `|| true`：go list 失败时仍会先吐部分包列表，残缺源码集可能漏掉更新的文件 → 放行。
  if ! ext_src_list="$(go list -deps ./extplugins/tool-kit 2>/dev/null \
    | sed -n 's#^github.com/nekoleamo/go-agent-harness/##p')"; then
    die "无法确定 tool-kit 源码集（go list -deps ./extplugins/tool-kit 失败），无法校验 extplugins 新鲜度"
  fi
  [ -n "$ext_src_list" ] || die "无法确定 tool-kit 源码集（go list -deps ./extplugins/tool-kit 输出为空），无法校验 extplugins 新鲜度"
  while IFS= read -r p; do
    [ -n "$p" ] || continue
    m="$(newest_mtime "$p")"
    [ "${m:-0}" -le "$ext_src_mtime" ] || ext_src_mtime="$m"
  done <<< "$ext_src_list"
  say "    extplugins=$ext_bin_mtime  tool-kit 源码最新=$ext_src_mtime"
  [ "$ext_bin_mtime" -gt 0 ] || die "缺 internal/embed/extplugins/<平台>/ 产物 —— 先跑:bash scripts/gen-extplugins.sh"
  [ "$ext_bin_mtime" -ge "$ext_src_mtime" ] || die "外部插件产物比 tool-kit 源码旧 ——
  goreleaser/CI 每次都重生成,本地这份是缓存 ⇒ 体积门与 tests/external_test.go 量的是**上一版插件**。
  先跑:bash scripts/gen-extplugins.sh"

  step "preflight · 静态检查(gate.sh)"
  bash scripts/gate.sh || die "gate.sh 红(gofmt / go vet ×3 / staticcheck ×3)"

  step "preflight · 覆盖率棘轮"
  local covdir; covdir="$(mktemp -d)"
  GAH_COVER_MERGE_DIR="$covdir" bash scripts/coverage-check.sh || die "覆盖率门红(棘轮只许上调)"
  rm -rf "$covdir"

  if [ "$FAST" = 1 ]; then
    say ""
    say "preflight(--fast):跳过交叉编译 / desktop / web 全套 / 体积门"
    return 0
  fi

  step "preflight · 前端(vue-tsgo + 单测 + 布局护栏)"
  ( cd web-src
    npm run typecheck || die "vue-tsgo 有错"
    npm test           || die "前端单测红"
    GAH_LAYOUT_REQUIRE=1 npm run test:layout || die "布局护栏红(本地产物;它跑的是 web/dist)"
  )

  step "preflight · 桌面壳(mygo:go vet + go test + 构建)"
  # 壳是**独立 module**:根目录 ./... 覆盖不到,且它不在 workspace(要 go 1.27.3)⇒ GOWORK=off。
  # 2026-11-20 Wails 壳已删;这里是唯一一套壳门(vet/test 保正确性,构建保链接期不炸)。
  ( cd desktop/mygo
    GOWORK=off go vet ./...    || die "桌面壳(mygo)go vet 红"
    GOWORK=off go test ./...   || die "桌面壳(mygo)单测红"
    GOWORK=off CGO_ENABLED=0 go build -o /tmp/gah-desktop-mygo-preflight . || die "桌面壳(mygo)构建红"
  )

  step "preflight · 体积门(四目标)"
  # **必须 --all**:本机是 darwin/arm64,只量它会漏掉 amd64 —— 2026-12-13 发 v0.11.0 就是这么
  # 漏的(preflight 绿、推上去 CI 红:darwin/amd64 36.45 / windows/amd64 36.56 > 35,而 arm64
  # 34.02 一直绿)。体积门的口径是「四个目标都在门内」,不是「我这台机器在门内」。
  bash scripts/size-check.sh --all || die "体积门红"

  step "preflight · 交叉编译矩阵(darwin/windows × amd64/arm64)"
  local t
  for t in darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do
    GOOS="${t%/*}" GOARCH="${t#*/}" CGO_ENABLED=0 go build ./... || die "交叉编译红:$t"
    say "    OK $t"
  done
  step "preflight 全绿"
}

# ───────────────────────────── wait ─────────────────────────────
# 等 master 上**当前提交**的 CI 三 job(test / test-windows / test-windows-arm64)全绿。v0.5.0/v0.5.1 就是漏了这一步。
wait_ci() {
  need_cmd gh
  local sha; sha="$(git rev-parse HEAD)"
  step "wait · 等 master 的 CI($sha)"
  say "    超时 ${TIMEOUT}s(超时按**红**处理,不当「还在跑」)"

  # 推表可能比 run 列表快(旧 run 先返回);等本次提交的 run 出现。
  local run="" i
  for i in $(seq 1 20); do
    run="$(gh run list --repo "$GH_REPO" --commit "$sha" --json databaseId,workflowName \
             -q '[.[] | select(.workflowName == "ci")][0].databaseId' 2>/dev/null || true)"
    [ -n "$run" ] && break
    sleep 5
  done
  [ -n "$run" ] || die "等了 100s 还没出现本次提交的 CI run(确认已 push master:git log -1 --oneline)"

  local deadline=$(( $(date +%s) + TIMEOUT ))
  while :; do
    [ "$(date +%s)" -lt "$deadline" ] || die "等 CI 超时(${TIMEOUT}s)。别急着打 tag —— 本次已有两版是把红 CI 发出去的"
    local status conclusion
    status="$(gh_run_field "$run" status)"
    [ "$status" = completed ] && break
    sleep 20
  done
  conclusion="$(gh_run_field "$run" conclusion)"

  # 逐 job 判绿 —— 「workflow 成功」在有 job 被 skip 时也会为真。
  #
  # 空结果要**重试**再判红(2026-10-30 实测):run 刚落 completed 的那几十秒里,
  # `gh run view --json jobs` 偶尔回一个缺项的列表,`|| echo missing` 会把它记成
  # 「红 = missing」,而 `gh run view --json jobs` 重跑一次就是 success。
  # 一次瞬时的 API 抖动不该等于「CI 红了」—— 这条门要拦的是真红,不是网络。
  local j jc bad=0 tries
  for j in "${CI_JOBS[@]}"; do
    jc=""
    for tries in 1 2 3; do
      jc="$(gh run view "$run" --repo "$GH_REPO" --json jobs \
             -q ".jobs[] | select(.name == \"$j\") | .conclusion" 2>/dev/null)"
      [ -n "$jc" ] && break
      sleep 5
    done
    if [ "$jc" = success ]; then
      say "    OK   $j"
    else
      say "    红   $j = ${jc:-<无此 job>}" >&2; bad=1
    fi
  done
  [ "$bad" = 0 ] || die "CI 有 job 非 success(run $run,conclusion=$conclusion)。红了不要打 tag"
  [ "$conclusion" = success ] || die "CI run $run 的 conclusion=$conclusion"
  say "    run $run 全部 $((${#CI_JOBS[@]})) 个 job 全绿"
}

# ───────────────────────────── tag ─────────────────────────────
# presetUpgradeNote [上个 tag] 发版说明里的「预置内容升级提示」。
#
# 为什么要脚本打印:预置角色的内容修订**到不了老用户**(EnsureRoles 对已存在的角色目录
# SkipDir,见 docs/PRESET_SKILLS.md §6);而 .goreleaser 关了 changelog、Release 正文只取
# commit 标题 —— 没有承载点时,升级用户永远不会知道该怎么办(2026-12-13 审查)。
#
# **清单不手写,按 git 派生**(2026-12-13 再审):手写清单一提交就漂 —— office-admin 是
# 新增角色(上个 tag 里没有目录),按 §6 的口径"升级即落地",根本不该出现在重放名单里。
# 这里分四类:
#   ① 目录已存在 + 非域包文件(role.yaml/AGENTS.md/skills)有变 → 必须重放;
#   ② 目录已存在 + 只改了 templates/recipes/ → **拷文件即可**(listAssets 运行时 ReadDir、
#      RoleSpec 装载时现填索引,所以域包不需要重放);
#   ③ 上个 tag 里没有这个目录 → 新增角色,升级即落地;
#   ④ HEAD 里已经没有这个目录 → 角色已下线:重启不会重放它(不要当成①去删),但本地目录
#      并非无害 —— roles.Store.List 仍把它列为可选角色,host-skills 的 roleSkillDirs 仍扫
#      它的 skills/ 且排在共享库之前(同名技能压住新版)⇒ 建议自行删掉进 .trash。
#
# 路径集必须用 **--no-renames** 取(2026-12-14 修):git 默认开改名检测,「旧角色目录被删 +
# 新角色目录内容相似」会被归成一条 rename,--name-only 只报新路径 ⇒ 已下线的角色根本
# 进不了循环(④ 永远是空),新用户头顶留着幽灵角色与压制技能也没人告诉他。
presetUpgradeNote() {
  local base="${1:-}"
  say ""
  say "---- 发版说明要带的一段(粘进 Release 正文与 Gitee 镜像说明) ----"
  if [ -z "$base" ]; then
    say "取不到上个 tag(首个版本?):预置角色若有内容变更,清单请对照 docs/PRESET_SKILLS.md §6 人工核对。"
    say "-----------------------------------------------------------"
    return 0
  fi
  local r files joined nonpack
  local -a replay=() copyonly=() added=() retired=()
  while IFS= read -r r; do
    [ -n "$r" ] || continue
    # 先判「HEAD 里还有没有这个目录」:被删除的预置角色一定也出现在 diff 里(role.yaml 显示为
    # 删除),不先拦就会被归进 REPLAY —— 而 seed 里已经没有它,重启不会重放,那段"删了再重启"
    # 的建议对用户是纯损失(2026-12-13 审查)。
    if ! git cat-file -e "HEAD:internal/embed/seed/roles/${r}" 2>/dev/null; then
      retired+=("$r")
      continue
    fi
    if ! git cat-file -e "${base}:internal/embed/seed/roles/${r}" 2>/dev/null; then
      added+=("$r")
      continue
    fi
    files="$(git diff --no-renames --name-only "${base}"..HEAD -- "internal/embed/seed/roles/${r}")"
    # 不用 `… | grep -q`(2026-12-15 审查实测):-q 命中即退出,上游 grep/printf 写不动就收到
    # SIGPIPE,而本脚本是 pipefail ⇒ 整条管道 141 ⇒ if 判假,该角色被**误归** copyonly,
    # 发版正文就少一条「必须重放」的告知。先取进变量再判空(末尾的 `|| true` 必须
    # 保留:无匹配时 grep 自己就是 1,不加会被 set -e 直接打断)。
    nonpack="$(printf '%s\n' "$files" | grep -vE '/(templates|recipes)/' || true)"
    if [ -n "$nonpack" ]; then
      replay+=("$r")
    else
      copyonly+=("$r")
    fi
  done < <(git diff --no-renames --name-only "${base}"..HEAD -- internal/embed/seed/roles | awk -F/ 'NF>=6 {print $5}' | sort -u)

  if [ ${#replay[@]} -eq 0 ] && [ ${#copyonly[@]} -eq 0 ] && [ ${#added[@]} -eq 0 ] && [ ${#retired[@]} -eq 0 ]; then
    say "自 ${base} 以来没有预置角色内容变更。"
    say "-----------------------------------------------------------"
    return 0
  fi
  say "预置角色内容有更新。**升级用户默认拿不到旧目录里的新内容**:EnsureRoles 对已存在的角色目录整体跳过。"
  if [ ${#retired[@]} -gt 0 ]; then
    joined="$(IFS=', '; echo "${retired[*]}")"
    say "- **已下线**的预置角色(新版 seed 里没有这个目录,重启不会重放):${joined}"
    say "  但它不是无害的:角色列表仍会列出它,且它的私有技能仍参与索引、**同名时压住新版共享技能**。"
    say "  建议自行删掉(设置 → 角色 → 删除,进 .trash 可恢复)。**不要**把它当成「要重放」去删"
    say "  —— 删了不会重放回来(新版压根没有它)。⚠ 若它正是**当前角色**,后端会拒删:先切到"
    say "  其它角色(或 /role none),再删。"
  fi
  if [ ${#replay[@]} -gt 0 ]; then
    joined="$(IFS=', '; echo "${replay[*]}")"
    say "- 需要**重放**的既有角色(role.yaml / AGENTS.md / skills 有变,只拷域包不够):${joined}"
    say "  两步:桌面端「设置 → 角色」删掉该角色(进 .trash,可恢复)→ 重启 gah。"
    say "  ⚠ 删目录会一并带走你自己改过的 role.yaml / AGENTS.md:先备份再删。从 .trash 恢复"
    say "    与拿到新版 role.yaml 二者不可兼得 —— 要保留自己的改动,就照新版 role.yaml 手工合并。"
  fi
  if [ ${#copyonly[@]} -gt 0 ]; then
    joined="$(IFS=', '; echo "${copyonly[*]}")"
    say "- 只需**拷文件**的既有角色(本次只改了 templates/ recipes/):${joined}"
    say "  域包按目录现扫、装载时填索引 —— 把新版 templates/ recipes/ 拷进数据根下对应角色目录即可,"
    say "  不需要删角色,也不必重启(下一轮装配后生效)。"
  fi
  if [ ${#added[@]} -gt 0 ]; then
    joined="$(IFS=', '; echo "${added[*]}")"
    say "- 新增角色(上个 tag 里没有这个目录,升级即落地,不用动):${joined}"
  fi
  say "详:仓库内 docs/PRESET_SKILLS.md §6(与本块同批更新)。"
  say "-----------------------------------------------------------"
}

# 默认**只打印将执行的命令**;`--yes` 才真推。tag 一旦推出,产物即公开。
do_tag() {
  [ -n "$TAG" ] || die "用法:release.sh tag <vX.Y.Z> --yes"
  git rev-parse -q --verify "refs/tags/$TAG" >/dev/null 2>&1 && die "tag $TAG 已存在"
  # 与 preflight 同一判据(wf 台账目录已豁免);这里自己再判一次:preflight 与 tag 可分开放跑。
  local dirty
  dirty="$(worktree_dirty)"
  note_exempted
  if [ -n "$dirty" ]; then
    printf '%s\n' "$dirty" | sed 's/^/    /'
    die "工作树不干净,不打 tag(已豁免 .pi/wf/ 台账目录)"
  fi
  git fetch origin master --quiet
  [ "$(git rev-parse HEAD)" = "$(git rev-parse origin/master)" ] \
    || die "本地 HEAD 不等于 origin/master —— 先 push 再打 tag"

  # 不依赖会话记忆:重新判一次「本次提交的 master CI 是否已绿」。
  need_cmd gh
  local sha run status conclusion
  sha="$(git rev-parse HEAD)"
  run="$(gh run list --repo "$GH_REPO" --commit "$sha" --json databaseId,workflowName \
         -q '[.[] | select(.workflowName == "ci")][0].databaseId' 2>/dev/null || true)"
  [ -n "$run" ] || die "本次提交还没有 CI run —— 先 push master 并跑完 CI(release.sh wait)"
  status="$(gh_run_field "$run" status)"
  conclusion="$(gh_run_field "$run" conclusion)"
  [ "$status" = completed ] && [ "$conclusion" = success ] \
    || die "master 的 CI 还没绿(status=$status conclusion=$conclusion)。**tag 一推产物就公开** —— 先跑 release.sh wait"

  # 两种路径都打:这段是要人手粘进 Release 正文的,打一次在 dry-run 里就能拿去用。
  # 清单按「上个 tag..HEAD」派生(不手写 —— 手写的清单一次提交就漂)。
  presetUpgradeNote "$(git describe --tags --abbrev=0 2>/dev/null || true)"
  if [ "$YES" != 1 ]; then
    say "将执行:"
    say "  git tag $TAG"
    say "  git push origin $TAG"
    say "没带 --yes,到此为止(这是有意的:tag 不可撤回)"
    return 0
  fi
  git tag "$TAG"
  git push origin "$TAG"
  step "tag $TAG 已推 —— release-cli / release-desktop 会自动开跑"
}

# ───────────────────────────── watch ─────────────────────────────
watch_release() {
  need_cmd gh
  [ -n "$TAG" ] || die "用法:release.sh watch <vX.Y.Z>"
  step "watch · 盯 ${RELEASE_WORKFLOWS[*]} 到终态"
  local deadline=$(( $(date +%s) + TIMEOUT ))
  local w run status conclusion bad=0
  for w in "${RELEASE_WORKFLOWS[@]}"; do
    run=""
    local i
    for i in $(seq 1 20); do
      run="$(gh run list --repo "$GH_REPO" --workflow "$w" --json databaseId,headBranch \
             -q "[.[] | select(.headBranch == \"$TAG\")][0].databaseId" 2>/dev/null || true)"
      [ -n "$run" ] && break
      sleep 5
    done
    [ -n "$run" ] || die "$w 没找到 tag $TAG 的 run"
    while :; do
      [ "$(date +%s)" -lt "$deadline" ] || die "等 $w 超时(${TIMEOUT}s)"
      status="$(gh_run_field "$run" status)"
      [ "$status" = completed ] && break
      sleep 20
    done
    conclusion="$(gh_run_field "$run" conclusion)"
    if [ "$conclusion" = success ]; then say "    OK   $w (run $run)"; else say "    红   $w = $conclusion" >&2; bad=1; fi
  done
  [ "$bad" = 0 ] || die "有 workflow 红。修好可用 workflow_dispatch 补发,或按方案 §5 的红线人工判断"

  # desktop-latest.json 只由 release-desktop 的 merge job 生成;缺了它 updater 端点会 404。
  local assets has_latest
  assets="$(gh release view "$TAG" --repo "$GH_REPO" --json assets -q '.assets[].name' 2>/dev/null || true)"
  # 同上:不用 `… | grep -qx`(pipefail + SIGPIPE 会让命中变成 141 ⇒ 反向误 die)。
  has_latest="$(printf '%s\n' "$assets" | grep -x 'desktop-latest.json' || true)"
  [ -n "$has_latest" ] \
    || die "Release $TAG 没有 desktop-latest.json —— release-desktop 的 merge job 没成功。updater 端点会 404(用户端显示「暂无可用更新」)"
  say "    Release 资产 $(printf '%s\n' "$assets" | grep -c . ) 件,含 desktop-latest.json"
  say ""
  say "    ⚠ GitHub 侧到此为止,**这个版本还没发完**:Gitee 镜像与端点回查在后面。"
  say "      updater 的第一顺位端点是 Gitee(raw/master/desktop-latest.json),GitHub 只是兜底;"
  say "      它不跑到本次 tag,国内用户的「检查更新」就看不到这一版(2026-10-10 v0.6.1 真踩过)。"
  say "      接着跑其中一条:"
  say "        bash ~/.pi/agent/local/gitee-release.sh $TAG    # 镜像 + 逐字节核对 + 端点回查"
  say "        bash scripts/release.sh finish $TAG            # 只判「是否已发完」(只读,不需 token)"
}

# ───────────────────────────── verify ─────────────────────────────
# 产物校验门:摘要在账、逐平台 ed25519 验签、zip 唯一顶层条目。
#
# 旧链是 `node scripts/verify-release.mjs`(Tauri latest.json 口径),随旧链一起删除了;
# 新口径全部在 `desktopman verify-release` 里 —— 与 sign/verify 共用同一份算法,
# 不再有「发布工具一套、校验脚本另一套」的漂移风险。
do_verify() {
  need_cmd go
  [ -n "$TAG" ] || die "用法:release.sh verify <vX.Y.Z> [--dir <产物目录>]"
  step "verify · 产物校验门(desktopman verify-release)"
  if [ "$SKIP_VERIFY" = 1 ]; then
    say "  --skip-artifacts:已跳过(**不是通过**)"
    return 0
  fi
  local dir="${MIRROR_DIR:-${GAH_MIRROR_DIR:-}}"
  if [ -z "$dir" ]; then
    need_cmd gh
    dir="$(mktemp -d)"
    say "  下载 Release 产物 → $dir"
    mirror_fetch "$dir" "$TAG" || die "Release $TAG 上没有可校验的桌面产物"
  fi
  [ -d "$dir" ] || die "产物目录不存在:$dir"
  dir="$(cd "$dir" && pwd)"

  # 验签公钥:env 优先(--mirror 发布机上由外部入口注入);否则从本地私钥**推导**。
  # 本脚本仍然**不读任何 secrets 文件** —— 私钥是 desktopman 自己按路径读的,
  # 公钥只作为一行 hex 传给校验器。
  local pk="${GAH_DESKTOP_UPDATE_PUBKEY:-}" keyfile="${GAH_DESKTOP_UPDATE_KEY:-$HOME/.gah-desktop/update.key}"
  if [ -z "$pk" ] && [ -f "$keyfile" ]; then
    pk="$(go run ./desktop/desktopman pubkey --key "$keyfile" 2>/dev/null || true)"
  fi
  [ -n "$pk" ] || die "没有验签公钥:设 GAH_DESKTOP_UPDATE_PUBKEY,或把私钥放在 ~/.gah-desktop/update.key。
  发版必须验签 —— 只比摘要的「通过」等于没验(清单与产物可被一起替掉)。"
  go run ./desktop/desktopman verify-release --dir "$dir" --pubkey "$pk" --expect "$(ver_of "$TAG")" \
    || die "产物校验不过(逐平台验签 / 摘要 / zip 顶层条目)"
}

# ───────────────────────────── mirror ─────────────────────────────
# Gitee 国内镜像。**只认 env 的 GITEE_TOKEN** —— 本脚本不读任何 secrets 文件。
#
# 为什么要求显式 --mirror:这是整条链里**唯一写外部平台**的一步。默认发生太容易被顺手带过。
do_mirror() {
  need_cmd curl; need_cmd jq; need_cmd gh
  [ -n "$TAG" ] || die "用法:release.sh mirror <vX.Y.Z> --mirror"
  [ "$MIRROR" = 1 ] || die "镜像会写 Gitee(建 Release / 传附件 / 推快照 / 改用户端的第一顺位端点),必须显式 --mirror"
  [ -n "${GITEE_TOKEN:-}" ] || die "缺 env 的 GITEE_TOKEN。
  本脚本**刻意不读 secrets 文件** —— 凭据引入在仓库外:
    bash ~/.pi/agent/local/gitee-release.sh $TAG   (它只做「引凭据 + 调本脚本」这一件事)"

  local dir="${GAH_MIRROR_DIR:-$(mktemp -d)}"
  mkdir -p "$dir"; dir="$(cd "$dir" && pwd)"

  # 1) 拉齐 GitHub Release 上的桌面产物(经 gh-proxy;本机直连拉 25MB 级附件会长时间 0 字节停滞)
  step "mirror 1/4 · 按 Release 资产清单拉齐产物 → $dir"
  mirror_fetch "$dir" "$TAG" || die "按 Release 清单拉取桌面产物失败(此时**还没上传任何东西**,修好后重跑安全)"

  # 2) 上传 + 回查匿名直链
  step "mirror 2/4 · 上传桌面附件 + 回查匿名直链"
  bash scripts/mirror-gitee.sh upload "$TAG" "$dir" || die "上传/回查失败"

  # 3) 逐字节核对(实现见 mirror_bytecheck:verify-mirror 子命令也走它,不留第二份)
  step "mirror 3/4 · 逐字节核对(本地 sha256 == Gitee 直链 sha256)"
  mirror_bytecheck "$dir" "$TAG" || die "附件内容与本地副本不一致 —— 先别推更新表(否则线上指向一个换过的包)。
  **不要盲目重跑**:重跑 = 「先删后传」,半途失败会留下缺件。
  只补核对那一步(不碰远端):bash scripts/release.sh verify-mirror $TAG --dir $dir"

  # 4) 推快照 + 注表
  # 表名是 desktop-latest.json(壳读 raw/master/desktop-latest.json;旧链叫 latest.json)。
  local snap="$REPO_ROOT/dist-desktop/gitee/desktop-latest.json"
  [ -f "$snap" ] || die "缺 Gitee 版更新表:$snap(由 mirror-gitee.sh upload 生成)"
  step "mirror 4/4 · 推代码快照 + 注入 desktop-latest.json"
  GAH_EXTRA_FILES="$snap:desktop-latest.json" bash scripts/sync-gitee.sh || die "推快照失败"
}

# ───────────────────────────── verify-mirror ─────────────────────────────
# 只做 mirror 的第 3 步(逐字节核对),**不碰远端**:不建 Release、不传附件、不推快照。
#
# 为什么需要它(2026-10-08 发 v0.5.12 踩到):mirror 的第 3 步在**网络抖动**下会判红
# (回查时 curl 连不上代理/直链截断),而那时 6 件附件其实已经全部传完且直链 200。
# 脚本自己的告诫是「不要盲目重跑(重跑=先删后传,半途失败会留下缺件)」——
# 却一直没有「只重跑第 3 步」的入口,只能手工拼 curl 逐件比对。这条子命令补的就是那个缺口。
#
# 也**不需要 GITEE_TOKEN**:核对读的是 Gitee 的**匿名**直链,一个字节都不写。
do_verify_mirror() {
  need_cmd curl
  [ -n "$TAG" ] || die "用法:release.sh verify-mirror <vX.Y.Z> --dir <本地产物目录>
  目录里应放着该 tag 的桌面临产物(mirror 用 GAH_MIRROR_DIR 跑过一次就会留在那里)。"
  local dir="${MIRROR_DIR:-${GAH_MIRROR_DIR:-}}"
  [ -n "$dir" ] || die "需 --dir <目录>(或 GAH_MIRROR_DIR)。
  核对是「本地副本 ↔ Gitee 直链」的比对,没有本地副本无从比起 ——
  刻意**不**用「先下再比」的方式糊过去:那样比的还是网络,不是发布结果。"
  [ -d "$dir" ] || die "目录不存在:$dir"
  dir="$(cd "$dir" && pwd)"

  # 本地空目录时按 Release 清单拉一次(复用 mirror 的同一段实现,不另写一份)
  if [ -z "$(attach_list "$dir")" ]; then
    need_cmd gh
    say "本地目录里没有桌面临产物 → 先按 Release 资产清单拉齐(走 GH_PROXY)"
    mirror_fetch "$dir" "$TAG" || die "按 Release 清单拉取失败 —— 核对没有本地副本可比(本命令不写远端;可稍后重试)"
  fi

  step "verify-mirror · 逐字节核对(本地 sha256 == Gitee 直链 sha256;不写远端)"
  mirror_bytecheck "$dir" "$TAG" || die "核对未过。
  若失败项是「拉取失败」而附件曾传上去过,先分清是**没传上去**还是**网络抖动**:
    curl -sIL <直链>   # 200 = 在;404 = 真缺
  确认「只是核对那一步没跑完」时,换网络/重试本命令即可;不必重跑 mirror(那是先删后传)。"
  say ""
  say "核对通过:本地副本与 Gitee 直链逐字节一致。"
  say "  注:本命令只读 —— 附件是否齐全仍需自行看一眼 Release 页(或跑 release.sh mirror)。"
}

# ─────────────────── mirror 的两个可复用步骤 ───────────────────
# 为什么要抽出来:mirror 第 3 步(逐字节核对)在**网络抖动**下会判红,而那时附件其实
# 已经全部传完了 —— 脚本自己的告诫是「不要盲目重跑(重跑=先删后传,半途失败会留下缺件)」,
# 却一直没有「只重跑第 3 步」的入口,只能手工拼 curl。抽成函数后 verify-mirror 复用它,
# 核对逻辑仍然只有一份(第二份 = 第二份事实源,本脚本头部明令禁止)。

# 桌面产物文件名口径(Go+Wails 链,2026-10-30 起):
#   升级包    gah-<ver>-<triple>.zip(mac 是 gah-<ver>-<triple>.app.zip;triple 如 aarch64-apple-darwin)
#   首装包    gah-<ver>-setup.exe(windows NSIS)/ *.dmg(mac,可选)
#   便携包    gah-<ver>-portable-<triple>.zip
#   清单/校验和 desktop-latest.json / checksums-desktop.txt
#
# mirror_fetch 的判据分两层:`is_desktop_asset` 决定「哪些算桌面产物」,
# 版本闸(gah-<ver>-*)决定「是不是本 tag 的」。mirror-gitee.sh 的 belongs_to_tag
# 用同一套规则(两个脚本各一份字面量是不得已 —— 但规则本身只有一句:文件名里带本版号)。
is_desktop_asset() {
  case "$1" in
    desktop-latest.json|checksums-desktop.txt) return 0 ;;
    *.app.zip|*-setup.exe|*.dmg|*-portable-*.zip) return 0 ;;
    gah-*-apple-darwin.zip|gah-*-pc-windows-msvc.zip) return 0 ;;
  esac
  return 1
}

# mirror_fetch 按 Release 资产清单把桌面临产物拉到 $1(标签 $2)。
# 目录**先清空**:它是复用的,上一次发版的包还躺在里面 —— 旧脚本会把它们一并传进本 tag
# (v0.4.1 首次镜像时,v0.1.7 的两个安装包就被传到了 0.4.1 页面上)。
mirror_fetch() {
  local dir="$1" tag="$2" names f
  names="$(gh release view "$tag" --repo "$GH_REPO" --json assets -q '.assets[].name' 2>/dev/null || true)"
  names="$(printf '%s\n' "$names" | while IFS= read -r n; do
    [ -n "$n" ] || continue
    is_desktop_asset "$n" || continue
    echo "$n"
  done)"
  if [ -z "$names" ]; then
    say "    取不到资产清单(gh 缺失/未登录/无此 tag)→ 没有可拉的东西(不猜文件名)"
    return 1
  fi
  # 只删**桌面产物形状**的文件:目录是复用的(GAH_MIRROR_DIR 可以是用户指定目录),
  # 无差别 -delete 会把那里别的东西一起删掉。
  # 循环体**必须恒返 0**(用 if,不用 `… && …`):本脚本是 `set -euo pipefail`,
  # 而管道末组件的退出码取自「最后一次执行的循环体命令」。目录里只要有一个**非**桌面产物
  # 形状的文件被 find 排在最后,`is_desktop_asset … && rm …` 就是 1 ⇒ 管道 1 ⇒ 调用点
  # (do_mirror 1/4 与 do_verify_mirror 的裸调用)让整个发版脚本无提示退出 rc=1,
  # **而此刻旧产物已被删、什么都没上传**(2026-12-14 审查用真 is_desktop_asset 复现)。
  # 兄弟函数 release_asset_names 早就在 done 后写了 `|| true` 挡同一条 —— 两处口径对齐到 if。
  # ⚠ **管道右侧是子 shell**:里面的 `die`/`exit` 只能终止子 shell,不会停住主脚本
  # (2026-12-14 审查实测:调用点 `mirror_fetch … || die` 又会禁用函数体内的 errexit,
  #  于是旧写法即使子 shell 里 exit 1,函数仍继续下载并按末条返 0)。所以必须用 `||`
  # 把管道状态接住再显式判 —— 删不干净就不能往下走:下一步会把上一版包传进本 tag。
  local clean_rc=0
  find "$dir" -maxdepth 1 -type f -print | while IFS= read -r old; do
    if is_desktop_asset "$(basename "$old")"; then
      rm -f "$old" || { say "!! 删不掉旧产物 $old(目录只读/无权限?)"; exit 1; }
    fi
  done || clean_rc=1
  [ "$clean_rc" = 0 ] || die "旧产物没删干净 → 停在这里(**未上传任何东西**)。修好目录权限后重跑,重跑安全"
  # 代理前缀:**空格分隔的候选列表,按序试**。未设置 = 默认公共代理;`none`/`direct`/空 = 直连。
  # 为什么是候选列表:公共代理会整片抖动(2026-10-30 发 v0.8.1 实测:同一个
  # checksums-desktop.txt,gh-proxy.com 5 次成功 2 次、ghfast.top 0 次、
  # 直连稳定;而 20MB 的 setup.exe 反过来只有代理能过)。单件只试一个源时,
  # 一次抖动就让整段 mirror 停摆 —— 而 mirror 第 2 步之后的重跑是「先删后传」,
  # 本来就不该重跑,代价全落在人身上。
  local pfs="${GH_PROXY-https://gh-proxy.com/}"
  local -a cands=()
  local p
  set -f   # 空格分词是有意接口，但不能让 * ? [ 被当前工作树 glob 展开
  for p in $pfs; do
    case "$p" in none|direct|NONE|DIRECT) cands+=("") ;; *) cands+=("$p") ;; esac
  done
  set +f
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    say "    拉取 $f …"
    local ok=0 try
    for p in "${cands[@]}"; do
      for try in 1 2; do
        if curl -fsSL --connect-timeout 20 --max-time 900 -o "$dir/$f" \
             "${p}https://github.com/${GH_REPO}/releases/download/${tag}/${f}"; then ok=1; break 2; fi
        say "      ${p:-直连} 第 $try 次失败,2s 后重试…"
        sleep 2
      done
    done
    [ "$ok" = 1 ] || die "拉取 $f 失败(试过 ${#cands[@]} 个源;可用 GH_PROXY=\"<前缀1> <前缀2> none\" 再跑 —— 此时还没上传任何东西,重跑安全)"
  done <<< "$names"
}

# release_asset_names 打印该 tag 上「该镜像」的资产名(仅产物,不含清单/校验和:
# 清单两边内容本就不同 —— Gitee 那份把 URL 换到了 Gitee 直链)。
# gh 不可用时打不出东西 —— 调用方要能容忍。
release_asset_names() {
  gh release view "$1" --repo "$GH_REPO" --json assets -q '.assets[].name' 2>/dev/null \
    | while IFS= read -r n; do
        case "$n" in
          desktop-latest.json|checksums-desktop.txt) continue ;;
        esac
        is_desktop_asset "$n" && echo "$n"
      done || true
}

# mirror_bytecheck 逐字节核对:本地副本 vs Gitee 匿名直链(标签 $2)。
# 返回 0 = 全部一致;1 = 有差异/缺失/拉不下来。
#
# 为何值得单独当一道门:同名**先删后传**若中途失败/截断,updater 只会发现「下到的包签名
# 不对」,而人眼看到的是「附件在、URL 200」—— 这一步把它变成机器判定。
#
# 核对清单取**本地文件 ∪ Release 资产名**:只迭代本地的话,「某件压根没传上去」
# 这种最该抓的情况反而看不见(本地有、远端没有 → 直链 404 → 会被抓到;
# 本地没有、远端也没有 → 两边都漏,但 Release 清单里有 ⇒ 靠并集兜住)。
mirror_bytecheck() {
  local dir="$1" tag="$2" bad=0 f name url tmp a b
  local names; names="$(attach_list "$dir" | while IFS= read -r x; do basename "$x"; done)"
  names="$(printf '%s\n%s\n' "$names" "$(release_asset_names "$tag")" | sed '/^$/d' | sort -u)"
  [ -n "$names" ] || { say "    没有可核对的产物(本地空 + 取不到 Release 清单)" >&2; return 1; }
  while IFS= read -r name; do
    [ -n "$name" ] || continue
    f="$dir/$name"
    if [ ! -f "$f" ]; then
      say "    本地缺失 $name(Release 清单里有,本地副本里没有 → 没法比对)" >&2
      bad=1; continue
    fi
    url="https://gitee.com/${GITEE_REPO}/releases/download/${tag}/${name}"
    tmp="$(mktemp)"
    if ! curl -fsSL --connect-timeout 20 --max-time 900 -o "$tmp" "$url"; then
      say "    拉取失败:${name}(直链取不到 —— 是没传上去,还是网络抖动?可用 curl -sIL '${url}' 复核)" >&2
      rm -f "$tmp"; bad=1; continue
    fi
    a="$(sha256_of "$f")"; b="$(sha256_of "$tmp")"; rm -f "$tmp"
    if [ "$a" = "$b" ]; then say "    OK   $name  $(printf '%s' "$a" | cut -c1-16)…"
    else say "    不一致 $name:本地 ${a:0:16}… vs Gitee ${b:0:16}…" >&2; bad=1; fi
  done <<< "$names"
  return "$bad"
}

attach_list() {
  # 便携包一并上传:它不进 desktop-latest.json(updater 只装升级包),但分发靠人工链接,
  # 不镜像等于国内用户拿不到(见 mirror-gitee.sh collect 的注释)。
  find "$1" -maxdepth 1 -type f \( -name '*.app.zip' -o -name '*-setup.exe' -o -name '*.dmg' \
       -o -name '*-portable-*.zip' -o -name 'gah-*-pc-windows-msvc.zip' \) 2>/dev/null | sort
}

sha256_of() {
  if command -v sha256sum >/dev/null; then sha256sum "$1" | awk '{print $1}'
  else shasum -a 256 "$1" | awk '{print $1}'; fi
}

# ───────────────────────────── endpoint ─────────────────────────────
# 桌面壳的**第一顺位**更新端点。端点停在旧版是**可接受的安全态** —— 要如实说,不要粉饰。
do_endpoint() {
  need_cmd curl; need_cmd jq
  [ -n "$TAG" ] || die "用法:release.sh endpoint <vX.Y.Z>"
  step "endpoint · 回查壳的第一顺位端点"
  local url="https://gitee.com/${GITEE_REPO}/raw/master/desktop-latest.json"
  # Gitee raw 是 302 → raw.giteeusercontent.com,必须 -L(少它只拿到 448 字节跳转页,
  # jq 报 `Invalid numeric literal` —— 2026-09-27 踩过,别当「回源延迟」)。
  local got="" i
  for i in $(seq 1 5); do
    got="$(curl -fsSL "$url" 2>/dev/null | jq -r '.version' 2>/dev/null || true)"
    [ "$got" = "$(ver_of "$TAG")" ] && break
    say "    第 $i 次回查得到 '${got:-<不可解析>}',等 10s(刚推完可能有缓存)"
    sleep 10
  done
  curl -fsSL "$url" | jq -r '"  version=\(.version)",
    (.artifacts | to_entries[] | "  \(.key) → \(.value.url)")'
  say "    表地址:$url"
  [ "$got" = "$(ver_of "$TAG")" ] \
    || die "端点未对齐到 $TAG(当前 $got)。**这是可接受的安全态**:升级器不会指向未核验的字节"
}

# ─────────────────────────── finish(终局闸)───────────────────────────
# 判定「这个版本真的发完了」。只做两件**只读**的事:① GitHub 产物门 ② updater 第一顺位端点对齐。
#
# 为什么不把它编进 watch(2026-10-10 的取舍):watch 跑在 tag 之后、mirror 之前 ——
# 那一刻 Gitee 表**理应**还没本次 tag(要等 ⑥),所以那里判红是假的。真踩过的坑是**结尾**没人判:
# `all` 跑完、GitHub 全绿、Gitee 表停在旧版,于是「发版成功」而用户端找不到新版。
# 终局闸只重用一个判定实现(do_endpoint,本就重试 5×、对不上即 die)—— 不新增第二份口径。
do_finish() {
  local verify_ran="${1:-0}"
  step "finish · 终局闸(只读:这个版本真的发完了吗)"
  [ "$verify_ran" = 1 ] || [ "$SKIP_VERIFY" = 1 ] || do_verify "$TAG"
  if [ "$SKIP_MIRROR" = 1 ]; then
    say ""
    say "  !! 你显式选了 --skip-mirror:本次发版**不含 Gitee 镜像**。"
    say "     后果不是「少个功能」:updater 第一顺位端点是 Gitee,它不跑到本次 tag,"
    say "     国内用户的「检查更新」看不到这一版。随时可补做:"
    say "       bash ~/.pi/agent/local/gitee-release.sh $TAG"
    return 0
  fi
  do_endpoint "$TAG" || die "第一顺位端点未对齐 $TAG —— 上面就是原因"
  say ""
  say "  终局闸通过:GitHub 产物与第一顺位端点都对齐 $TAG —— 这一版发完了。"
}

# ───────────────────────────── all ─────────────────────────────
closeout() {
  step "收尾 · 待同步的文档(**脚本不代劳**,见方案 §4 决策 C)"
  cat <<EOF
  三份按 2026-10-01 决策**不入库**,且内容是判断不是机械替换,所以这里只打印清单:

  docs/VERIFY.md    §剩余任务快照:tag=$TAG · CI run 号 · 本轮真机**未做**的项
  docs/TODO_OVERVIEW.md  执行总览加一行;未完成项盘点按需
  DESIGN.md         §14.1 追加交付记录(批次号 + 结论 + 教训)

  本次可用的事实:
    tag          $TAG
    master sha   $(git rev-parse --short HEAD)
EOF
}

need_repo_scripts
# 位置参数已在解析时收进 ARGS;此处按子命令分派。
if [ "${#ARGS[@]}" -gt 0 ]; then TAG="${ARGS[0]}"; fi
set -- "${ARGS[@]:-}"
case "$sub" in
  preflight) preflight "$@" ;;
  wait)      wait_ci "$@" ;;
  tag)       do_tag "$@" ;;
  watch)     watch_release "$@" ;;
  verify)    do_verify "$@" ;;
  mirror)    do_mirror "$@" ;;
  verify-mirror) do_verify_mirror ;;
  endpoint)  do_endpoint "$@" ;;
  finish)    do_finish 0 ;;
  all)
    TAG="${TAG:-${1:-}}"
    [ -n "$TAG" ] || die "用法:release.sh all <vX.Y.Z> --yes --mirror(或 --skip-mirror)"
    # 镜像必选其一:默认「不做也不问」正是 v0.6.1 那类静默缺口的来源。
    [ "$MIRROR" = 1 ] || [ "$SKIP_MIRROR" = 1 ] \
      || die "all 必须显式选一个:--mirror(推荐;国内镜像 + 端点回查)或 --skip-mirror(明知不做才写,终局闸会打后果说明)"
    # 凭据**提前**判:否则要等四十分钟(等 CI + 盯两个 workflow)才在镜像那一步因缺 token 失败。
    if [ "$MIRROR" = 1 ] && [ -z "${GITEE_TOKEN:-}" ]; then
      die "--mirror 需要 env 里的 GITEE_TOKEN(本脚本**刻意不读** secrets 文件,引入在仓库外)。
  用入口:bash ~/.pi/agent/local/gitee-release.sh all $TAG —— 它定点引入凭据后调本脚本;或显式改用 --skip-mirror"
    fi
    preflight; wait_ci; do_tag "$TAG"; watch_release "$TAG"; do_verify "$TAG"
    [ "$MIRROR" = 1 ] && do_mirror "$TAG"
    do_finish 1   # verify 刚跑过;这里只判端点并给「发完了」的结论
    closeout ;;
  *) die "未知子命令:$sub(--help 看用法)" ;;
esac