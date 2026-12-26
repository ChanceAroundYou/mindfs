#!/usr/bin/env bash
# Exercise target filtering without building, publishing, contacting nodes, or restarting services.
set -euo pipefail
cd "$(dirname "$0")/.."
test "$(bash scripts/deploy-all.sh --list-targets)" = 'pc-wsl fn pc hasee home'
test "$(bash scripts/deploy-all.sh --skip-pc-wsl --skip-windows --list-targets)" = 'fn home'
test "$(bash scripts/deploy-all.sh --skip-fn --list-targets)" = 'pc-wsl pc hasee home'
test "$(bash scripts/deploy-all.sh --skip-pc-wsl --skip-fn --skip-windows --list-targets)" = 'home'
test "$(MINDFS_WIN_NODES=hasee bash scripts/deploy-all.sh --skip-pc-wsl --list-targets)" = 'fn hasee home'
