#!/usr/bin/env bash
# 单独部署 fn worker（监听 0.0.0.0:7331）。
# 用法: bash scripts/deploy-fn.sh [VERSION]
#       bash scripts/deploy-fn.sh --rollback
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.."; pwd)"
cd "$ROOT"
. "$ROOT/scripts/deploy-node-lib.sh"

FN_HOST="${MINDFS_FN_HOST:-fn}"
VERSION="${1:-${VERSION:-}}"

if [[ "$VERSION" == "--rollback" ]]; then
  node_step "fn 回滚到最近备份"
  node_rollback "$FN_HOST"
  echo "fn 回滚完成"
  exit 0
fi

[[ -n "$VERSION" ]] || VERSION="$(git describe --tags --match 'v[0-9]*.[0-9]*.[0-9]*' --exclude '*/*' --always 2>/dev/null || git rev-parse --short HEAD)"
STAGE=".mindfs-deploy"


step() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
ok()   { printf '    \033[32m✓\033[0m %s\n' "$*"; }
die()  { printf '    \033[31m✗ %s\033[0m\n' "$*" >&2; exit 1; }

step "本机构建 mindfs 二进制"
go build -ldflags "-X main.version=$VERSION -X mindfs/internal/deploy.Prefix=/mindfs" -o "$ROOT/mindfs" ./cli/cmd \
  || die "go build 失败"
ok "已构建 $VERSION"

step "推送产物到 fn"
tar -C "$ROOT" -cf - mindfs agents.json \
  | ssh -o BatchMode=yes -o ConnectTimeout=10 "$FN_HOST" \
      "set -euo pipefail; rm -rf ~/$STAGE; mkdir -p ~/$STAGE; tar -xf - -C ~/$STAGE" \
  || die "产物传输失败（$FN_HOST）"

step "登记 fn 的 relay"
if [[ "${MINDFS_RELAY_ENROLL:-0}" == "1" ]]; then
  if ! bash "$ROOT/scripts/relay-enroll.sh" --node fn --host "$FN_HOST" --no-wait; then
    printf '    \033[33m! relay 登记失败，继续安装；排查后重跑或 MINDFS_RELAY_ENROLL=0 跳过\033[0m\n'
  fi
else
  echo '跳过 relay 重签；需要轮换时设置 MINDFS_RELAY_ENROLL=1'
fi

step "fn 安装并重启"
backup="$(node_backup "$FN_HOST")"
[[ -n "$backup" ]] && ok "已备份现有二进制（$backup）" || echo '    节点上没有已安装二进制，跳过备份'
restart_mode="${MINDFS_FN_RESTART:-1}"
[[ $restart_mode == 0 || $restart_mode == 1 ]] || node_die "无效的重启参数"
remote_out="$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$FN_HOST" bash -s 2>&1 <<REMOTE
set -euo pipefail
install -m 0755 ~/$STAGE/mindfs             ~/.local/bin/mindfs
install -m 0644 ~/$STAGE/agents.json        ~/.local/share/mindfs/agents.json
rm -rf ~/$STAGE
if [[ "$restart_mode" == 1 ]]; then
systemctl --user restart mindfs
sleep 3
systemctl --user is-active --quiet mindfs || { echo 'fn 服务未 active'; exit 1; }
fi
~/.local/bin/mindfs --version
REMOTE
)" || node_die "fn 安装失败：$remote_out（回滚：bash scripts/deploy-fn.sh --rollback）"

local_sha="$(sha256sum "$ROOT/mindfs" | awk '{print $1}')"
node_verify_bytes "$FN_HOST" "$local_sha"

remote_version="$(printf '%s\n' "$remote_out" | sed -nE 's/^mindfs version: (.*)$/\1/p' | tail -1)"
[[ -n "$remote_version" ]] || die "读不出 fn 的版本号：$remote_out"
[[ "$remote_version" == "$VERSION" ]] || die "版本不一致：fn=$remote_version 本机=$VERSION"
# fn 的家目录在晚挂载卷上，user 单元 enabled but inactive 时实际由系统级 mindfs-ensure
# 兜底；is-active 可能探的不是在跑的那个进程，所以 /health 只报不改判。
if [[ $restart_mode == 1 ]] && ! node_health "$FN_HOST"; then
  printf '    \033[33m! fn /health 不通（二进制已就位，可能由 mindfs-ensure 兜底）：回滚 bash scripts/deploy-fn.sh --rollback\033[0m\n'
fi
ok "fn 已安装 $remote_version"
echo "fn 部署完成 $VERSION"