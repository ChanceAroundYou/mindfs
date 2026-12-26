#!/usr/bin/env bash
# Linux 节点（pc-wsl / fn）安装的备份、回滚与哈希对账。
#
# 为什么需要：这两台原先是 `install` 直接盖掉 ~/.local/bin/mindfs，装坏了只能回到
# 上一个 tag 重新构建部署；而且对账只看 `--version` 字符串——那是编译期 ldflag，
# 只证明「二进制自认为 vX」，不证明「落盘的字节就是本机构建产物」。
#
# 三条不变式（与 Windows 包通道同源，见 docs/windows-package-update.md）：
#   1. 替换前必须留时间戳备份，回滚是一条命令；
#   2. 对账用 sha256 字节比对，`--version` 只作辅助；
#   3. 健康判定探 /health 而不是 systemctl is-active —— fn 的家目录在晚挂载卷上，
#      user 单元 enabled but inactive，实际在跑的是系统级 mindfs-ensure 兜底单元，
#      `is-active mindfs` 探的不是那个进程。
#
# 由 deploy-wsl.sh / deploy-fn.sh source；不单独执行。
set -euo pipefail

NODE_BACKUP_DIR="${MINDFS_NODE_BACKUP_DIR:-.mindfs-backups}"
NODE_HEALTH_PORT="${MINDFS_NODE_HEALTH_PORT:-7331}"

node_step() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
node_ok()   { printf '    \033[32m✓\033[0m %s\n' "$*"; }
node_die()  { printf '    \033[31m✗ %s\033[0m\n' "$*" >&2; exit 1; }

# 备份当前节点二进制；输出备份路径（没有则空）。
node_backup() {
  local host="$1" out
  out="$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$host" bash -s 2>&1 <<REMOTE
set -euo pipefail
bin=\$HOME/.local/bin/mindfs
if [[ -f "\$bin" ]]; then
  dir=\$HOME/$NODE_BACKUP_DIR/\$(date +%Y%m%d-%H%M%S)
  mkdir -p "\$dir"
  cp -p "\$bin" "\$dir/mindfs"
  echo "BACKUP=\$dir/mindfs"
else
  echo 'BACKUP='
fi
REMOTE
)" || node_die "$host 备份失败：$out"
  sed -nE 's/^BACKUP=//p' <<<"$out" | tail -1
}

# 装完后按字节对账：本机产物 sha256 必须等于节点落盘的 sha256。
node_verify_bytes() {
  local host="$1" local_sha="$2" out remote_sha
  out="$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$host" \
        'sha256sum ~/.local/bin/mindfs | awk "{print \$1}"' 2>&1)" \
    || node_die "$host 取不到已安装二进制的哈希：$out"
  remote_sha="$(tr -d '\r\n ' <<<"$out" | tail -1)"
  [[ -n "$remote_sha" ]] || node_die "$host 哈希为空：$out"
  [[ "$remote_sha" == "$local_sha" ]] \
    || node_die "$host 字节不一致：本机 $local_sha，节点 $remote_sha"
  node_ok "字节对账通过（sha256 $local_sha）"
}

# 回滚到最近一份备份。
node_rollback() {
  local host="$1" out
  out="$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$host" bash -s 2>&1 <<REMOTE
set -euo pipefail
dir=\$HOME/$NODE_BACKUP_DIR
[[ -d "\$dir" ]] || { echo "NO_BACKUP_DIR"; exit 1; }
latest="\$(ls -1 "\$dir" | sort -r | head -1)"
[[ -n "\$latest" ]] || { echo "NO_BACKUP"; exit 1; }
src="\$dir/\$latest/mindfs"
[[ -f "\$src" ]] || { echo "BAD_BACKUP \$src"; exit 1; }
install -m 0755 "\$src" \$HOME/.local/bin/mindfs
systemctl --user restart mindfs 2>/dev/null || true
sleep 2
echo "RESTORED=\$src"
REMOTE
)" || node_die "$host 回滚失败：$out"
  node_ok "$host 已回滚：$(sed -nE 's/^RESTORED=//p' <<<"$out" | tail -1)"
}

# 健康判定：探带部署前缀的 /mindfs/health。is-active 在 fn 上会探错单元（家目录晚挂载，实际由系统级
# mindfs-ensure 兜底），探不到端口不代表服务没跑。
node_health() {
  local host="$1" code
  if [[ "${MINDFS_CLI_ONLY:-0}" == 1 ]]; then
    [[ "$NODE_HEALTH_PORT" =~ ^[0-9]+$ ]] || return 1
    ssh -o BatchMode=yes -o ConnectTimeout=10 "$host" \
      "MINDFS_ADDR=http://127.0.0.1:$NODE_HEALTH_PORT/mindfs \$HOME/.local/bin/mindfs status --json" \
      | python3 -c 'import json,sys; sys.exit(0 if json.load(sys.stdin).get("role") == "worker" else 1)'
    return
  fi
  code="$(ssh -o BatchMode=yes -o ConnectTimeout=10 "$host" \
    "curl -s -o /dev/null -m 8 -w '%{http_code}' http://127.0.0.1:$NODE_HEALTH_PORT/mindfs/health 2>/dev/null || echo 000" \
    2>/dev/null | tr -d '\r\n ')" || code="000"
  [[ "$code" == "200" ]]
}
