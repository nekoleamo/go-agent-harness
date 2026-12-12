#!/usr/bin/env bash
# 开发用 workspace:让 gah 直接编**兄弟仓库**的工作副本,同时保持 go.mod 钉 tag。
#
# 为什么需要它(2026-12-13 定):go.mod 一旦 `replace => ../mnemo`,CI/发布机就解析不到
# 那份兄弟仓库(go.sum 里连一条记录都没有)⇒ 本地绿 ≠ 发布绿。反过来只钉 tag,跨仓改
# 代码时又看不到对方工作副本。解法是把"跨仓"放进**仓库外的 go.work**,用 GOWORK 选它:
# 仓库里提交的 go.work 只有 . 与 ./sdk(任何机器 clone 下来都能 build),这个文件只在本机用。
#
# 用法:
#   eval "$(bash scripts/dev-workspace.sh)"    # 导出 GOWORK(当前 shell 生效)
#   bash scripts/dev-workspace.sh --status     # 看当前是否已生效、解析到哪个 mnemo
#   bash scripts/dev-workspace.sh --off        # 打印关闭用的 unset(不改文件)
#
# 环境变量:MNEMO_REPO(兄弟仓库路径,默认 <gah>/../mnemo)、GAH_DEV_WORK(work 文件路径,
# 默认 ~/Documents/Working/gah-dev.work —— 落在仓库外,不会被 git 看到)。
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
gah=$(cd "$root" && pwd)
mnemo=${MNEMO_REPO:-$(cd "$root/.." && pwd)/mnemo}
work=${GAH_DEV_WORK:-$HOME/Documents/Working/gah-dev.work}

case "${1:-}" in
--off)
	echo "unset GOWORK"
	exit 0
	;;
--status)
	printf 'GOWORK=%s\n' "${GOWORK:-(未设置:走 go.mod 的 tag)}"
	if [ -n "${GOWORK:-}" ] && [ "$GOWORK" != off ]; then
		(cd "$gah" && go list -m -f '  解析到: {{.Dir}}' github.com/nekoleamo/mnemo 2>&1)
	fi
	exit 0
	;;
--help | -h)
	sed -n '2,22p' "$0" | sed 's/^# \{0,1\}//'
	exit 0
	;;
esac

if [ ! -d "$mnemo" ]; then
	echo "dev-workspace: 兄弟仓库不存在:$mnemo(用 MNEMO_REPO=<路径> 指定)" >&2
	exit 1
fi

mkdir -p "$(dirname "$work")"
want=$(
	cat <<EOF
// 本机开发用(不入库,由 scripts/dev-workspace.sh 生成)。
go 1.27.0

use (
	$gah
	$gah/sdk
	$mnemo
)
EOF
)
if [ "$(cat "$work" 2>/dev/null || true)" != "$want" ]; then
	printf '%s\n' "$want" >"$work"
	echo "dev-workspace: 已写入 $work" >&2
fi

echo "export GOWORK=$work"
