#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../../../../../.."
mkdir -p dist
out="$(mktemp -d "$PWD/dist/agy-handoff.XXXXXXXX")"
go test -c -o "$out/adapter.test" ./server/internal/agent/acp
unshare -Urn -- bash -euc '
  ip link set dev lo up
  exec env -i PATH=/usr/bin:/bin HOME="$1" AGY="$2" python3 "$3" "$1"
' -- "$out" "$(command -v agy)" "$PWD/server/internal/agent/acp/testdata/agy/gateway.py"
