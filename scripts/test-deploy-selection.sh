#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
test "$(bash scripts/deploy-all.sh --list-targets)" = 'pc-wsl hasee-wsl fn pc hasee home'
test "$(bash scripts/deploy-all.sh --skip-pc-wsl --skip-windows --list-targets)" = 'hasee-wsl fn home'
test "$(bash scripts/deploy-all.sh --skip-hasee-wsl --skip-fn --list-targets)" = 'pc-wsl pc hasee home'
test "$(bash scripts/deploy-all.sh --skip-pc-wsl --skip-hasee-wsl --skip-fn --skip-windows --list-targets)" = 'home'
test "$(MINDFS_WIN_NODES=hasee bash scripts/deploy-all.sh --skip-pc-wsl --skip-hasee-wsl --list-targets)" = 'fn hasee home'
