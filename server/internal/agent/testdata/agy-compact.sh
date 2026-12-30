#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../../../.."
mkdir -p dist
out="$(mktemp -d "$PWD/dist/agy-compact.XXXXXXXX")"
go build -o "$out/mindfs" ./cli/cmd
go test -c -o "$out/agent.test" ./server/internal/agent
unshare -Urn -- bash -euc '
  ip link set dev lo up
  cd "$1"
  exec env -i PATH=/usr/bin:/bin HOME="$1" TMPDIR="$1" LANG=C.UTF-8 AGY="$2" MINDFS_TEST_AGY_CLI="$1/mindfs" ./agent.test -test.v -test.run="^TestAGYNativeCompactLoopback$" -test.timeout=90s
' -- "$out" "$(command -v agy)"
