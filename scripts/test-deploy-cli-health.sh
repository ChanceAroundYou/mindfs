#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/deploy-node-lib.sh
HEALTH_RESPONSE='{"role":"worker"}'
ssh() { printf '%s\n' "$HEALTH_RESPONSE"; }
export MINDFS_CLI_ONLY=1
NODE_HEALTH_PORT=7341
node_health example
HEALTH_RESPONSE='{"role":"controller"}'
export HEALTH_RESPONSE
if node_health example; then echo 'controller must not pass worker health' >&2; exit 1; fi
NODE_HEALTH_PORT='7341;exit'
if node_health example; then echo 'invalid port accepted' >&2; exit 1; fi

for file in scripts/deploy-wsl.sh scripts/deploy-fn.sh; do
  if grep -q 'relay 登记失败，继续安装' "$file"; then echo "unsafe relay failure: $file" >&2; exit 1; fi
  grep -q 'relay 登记失败；必须先修复' "$file"
done
grep -q 'relay 材料保留在' scripts/relay-enroll.sh

# Windows 两个部署通道共用的后验应跳过内部端口，拒绝版本漂移。
eval "$(sed -n '/^win_probe_health() {/,/^}$/p' scripts/deploy-win.sh)"
NODE=example PREFIX=/mindfs VERSION=v-test
win_listening_ports() { printf '4321\n4322\n'; }
win_instance_ps() {
  [[ "$1" == *'status --json'* && "$1" == *'127.0.0.1:4322/mindfs'* ]] || return 1
  printf '%s\n' "$cli_version"
}
ps_run() { exit 1; }
ok() { :; }
die() { exit 1; }
cli_version=$VERSION
win_probe_health
cli_version=v-old
if (win_probe_health); then echo "stale edge version accepted" >&2; exit 1; fi
grep -Fq 'health_arg=" -CliOnly"' scripts/deploy-win.sh
grep -Fq '& $exe status --json' scripts/win/mindfs-updater.ps1
grep -Fq '[Console]::OutputEncoding = [System.Text.Encoding]::UTF8' scripts/win/mindfs-updater.ps1
