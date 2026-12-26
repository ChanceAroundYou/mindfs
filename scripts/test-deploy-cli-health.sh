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
