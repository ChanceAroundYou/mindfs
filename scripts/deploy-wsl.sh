#!/usr/bin/env bash
# 单独部署 pc-wsl worker（监听 127.0.0.1:7331）。
# 用法: bash scripts/deploy-wsl.sh [VERSION]
#       bash scripts/deploy-wsl.sh --rollback
#   主机/重启开关优先读新名 MINDFS_PCWSL_HOST / MINDFS_PCWSL_RESTART，
#   未设时回退旧名 MINDFS_WSL_HOST / MINDFS_WSL_RESTART（默认 pc-wsl、重启）。
#   MINDFS_PCWSL_RESTART=0  安装产物但不重启服务（有在跑的会话不能被打断时用；
#                           新二进制在下次重启后生效，进程内仍是旧版本）。
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.."; pwd)"
cd "$ROOT"
. "$ROOT/scripts/deploy-node-lib.sh"

WSL_HOST="${MINDFS_PCWSL_HOST:-${MINDFS_WSL_HOST:-pc-wsl}}"
VERSION="${1:-${VERSION:-}}"

if [[ "$VERSION" == "--rollback" ]]; then
  node_step "pc-wsl 回滚到最近备份"
  node_rollback "$WSL_HOST"
  echo "pc-wsl 回滚完成"
  exit 0
fi

[[ -n "$VERSION" ]] || VERSION="$(git describe --tags --always 2>/dev/null || git rev-parse --short HEAD)"
[[ -n "$VERSION" ]] || VERSION="$(git describe --tags --always 2>/dev/null || git rev-parse --short HEAD)"
STAGE=".mindfs-deploy"


step() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
ok()   { printf '    \033[32m✓\033[0m %s\n' "$*"; }
die()  { printf '    \033[31m✗ %s\033[0m\n' "$*" >&2; exit 1; }

step "本机构建 mindfs 二进制"
go build -ldflags "-X main.version=$VERSION -X mindfs/internal/deploy.Prefix=/mindfs" -o "$ROOT/mindfs" ./cli/cmd \
  || die "go build 失败"
ok "已构建 $VERSION"

step "推送产物到 pc-wsl"
tar -C "$ROOT" -cf - mindfs agents.json \
  | ssh -o BatchMode=yes -o ConnectTimeout=10 "$WSL_HOST" \
      "set -euo pipefail; rm -rf ~/$STAGE; mkdir -p ~/$STAGE; tar -xf - -C ~/$STAGE" \
  || die "产物传输失败（$WSL_HOST）"

step "登记 pc-wsl 的 relay"
if [[ "${MINDFS_RELAY_ENROLL:-1}" == "1" ]]; then
  if ! bash "$ROOT/scripts/relay-enroll.sh" --node pc-wsl --host "$WSL_HOST" --no-wait; then
    printf '    \033[33m! relay 登记失败，继续安装；排查后重跑或 MINDFS_RELAY_ENROLL=0 跳过\033[0m\n'
  fi
else
  echo 'MINDFS_RELAY_ENROLL=0：跳过 relay 登记'
fi

step "pc-wsl 安装并重启"
backup="$(node_backup "$WSL_HOST")"
[[ -n "$backup" ]] && ok "已备份现有二进制（$backup）" || echo '    节点上没有已安装二进制，跳过备份'
restart_mode="${MINDFS_PCWSL_RESTART:-${MINDFS_WSL_RESTART:-1}}"
remote_out="$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$WSL_HOST" bash -s 2>&1 <<REMOTE
set -euo pipefail
install -m 0755 ~/$STAGE/mindfs             ~/.local/bin/mindfs
install -m 0644 ~/$STAGE/agents.json        ~/.local/share/mindfs/agents.json
rm -rf ~/$STAGE
if [[ "$restart_mode" == "1" ]]; then
  systemctl --user restart mindfs
  sleep 3
  systemctl --user is-active --quiet mindfs || { echo 'pc-wsl 服务未 active'; exit 1; }
else
  echo 'MINDFS_PCWSL_RESTART=0：已安装但未重启（旧进程继续运行，新二进制下次启动生效）'
fi
~/.local/bin/mindfs --version
REMOTE
)" || { node_die "pc-wsl 安装失败：$remote_out（回滚：bash scripts/deploy-wsl.sh --rollback）"; }

local_sha="$(sha256sum "$ROOT/mindfs" | awk '{print $1}')"
node_verify_bytes "$WSL_HOST" "$local_sha"

remote_version="$(printf '%s\n' "$remote_out" | sed -nE 's/^mindfs version: (.*)$/\1/p' | tail -1)"
[[ -n "$remote_version" ]] || die "读不出 pc-wsl 的版本号：$remote_out"
[[ "$remote_version" == "$VERSION" ]] || die "版本不一致：pc-wsl=$remote_version 本机=$VERSION"
if [[ "$restart_mode" == "1" ]] && ! node_health "$WSL_HOST"; then
  printf '    \033[33m! pc-wsl /health 不通（二进制已就位）：回滚 bash scripts/deploy-wsl.sh --rollback\033[0m\n'
fi
ok "pc-wsl 已安装 $remote_version"
echo "pc-wsl 部署完成 $VERSION"