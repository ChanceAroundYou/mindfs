#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
test "$(bash scripts/deploy-all.sh --list-targets)" = 'pc-wsl hasee-wsl fn pc hasee home'
test "$(bash scripts/deploy-all.sh --skip-pc-wsl --skip-windows --list-targets)" = 'hasee-wsl fn home'
test "$(bash scripts/deploy-all.sh --skip-hasee-wsl --skip-fn --list-targets)" = 'pc-wsl pc hasee home'
test "$(bash scripts/deploy-all.sh --skip-pc-wsl --skip-hasee-wsl --skip-fn --skip-windows --list-targets)" = 'home'
test "$(MINDFS_WIN_NODES=hasee bash scripts/deploy-all.sh --skip-pc-wsl --skip-hasee-wsl --list-targets)" = 'fn hasee home'
test "$(bash scripts/deploy-all.sh --skip pc-wsl,hasee-wsl,fn,windows --list-targets)" = 'home'
test "$(bash scripts/deploy-all.sh --skip=pc,hasee-wsl --skip fn --list-targets)" = 'pc-wsl hasee home'
if bash scripts/deploy-all.sh --skip pc-wsl,unknown --list-targets >/dev/null 2>&1; then exit 1; fi
if bash scripts/deploy-all.sh --skip pc-wsl, --list-targets >/dev/null 2>&1; then exit 1; fi
test "$(bash scripts/deploy-all.sh --skip home,pc-wsl,fn,windows --list-targets)" = 'hasee-wsl'
test -z "$(bash scripts/deploy-all.sh --skip home,pc-wsl,hasee-wsl,fn,windows --list-targets)"
test "$(bash scripts/deploy-all.sh --no-push --skip home,pc-wsl,fn,windows --list-targets)" = 'hasee-wsl'
