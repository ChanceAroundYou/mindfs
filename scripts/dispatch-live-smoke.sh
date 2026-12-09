#!/usr/bin/env bash
# Live dispatch smoke. Refuses to run without an explicit opt-in because it
# starts real harness processes and, for the mindfs harness, creates a real
# session on the running daemon.
#
#   MINDFS_DISPATCH_LIVE=1 \
#   MINDFS_DISPATCH_BIN=./.tmp/mindfs-dispatch \
#   bash scripts/dispatch-live-smoke.sh
set -euo pipefail

if [ "${MINDFS_DISPATCH_LIVE:-}" != "1" ]; then
  echo "refusing: set MINDFS_DISPATCH_LIVE=1 to run live dispatch smoke" >&2
  exit 2
fi

BIN="${MINDFS_DISPATCH_BIN:-}"
if [ ! -x "$BIN" ]; then
  echo "refusing: set MINDFS_DISPATCH_BIN to a built mindfs binary" >&2
  exit 2
fi

OUT="${MINDFS_DISPATCH_RECEIPT_DIR:-docs/dispatch/receipts}"
PROMPT="${MINDFS_DISPATCH_PROMPT:-Reply with exactly: pong}"
HEALTH_URL="${MINDFS_DISPATCH_HEALTH_URL:-http://127.0.0.1:7331/mindfs/health}"
ROOT="${MINDFS_DISPATCH_ROOT:-mindfs}"
# On this node the Claude CLI goes through a gateway that may remap aliases to a
# different provider model. A receipt with exit 6 is a real mismatch probe, not
# a successful dispatch; choose a model the gateway serves if you need a match.
CLAUDE_MODEL="${MINDFS_DISPATCH_CLAUDE_MODEL:-haiku}"
mkdir -p "$OUT"

dispatched=0
failed=0

record_unsupported() {
  local harness=$1 reason=$2
  printf '{"harness":"%s","status":"unsupported_on_node","reason":"%s","checked_at":"%s"}\n' \
    "$harness" "$reason" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$OUT/$harness.unsupported.json"
  rm -f "$OUT/$harness.receipt.json"
  echo "$harness: unsupported_on_node ($reason)"
}

run_one() {
  local harness=$1 model=$2
  shift 2
  local receipt="$OUT/$harness.receipt.json"
  local scratch
  scratch=$(mktemp)
  set +e
  "$BIN" dispatch --timeout 3m "$@" "$harness" "$model" "$PROMPT" --receipt "$receipt" >/dev/null 2>"$scratch"
  local code=$?
  set -e
  rm -f "$OUT/$harness.unsupported.json"
  echo "$harness: exit=$code receipt=$receipt"
  if [ "$code" -ne 0 ]; then
    echo "  stderr: $(head -n 1 "$scratch")"
  fi
  rm -f "$scratch"
  dispatched=$((dispatched + 1))
  if [ "$code" -ne 0 ]; then
    failed=$((failed + 1))
  fi
}

if command -v claude >/dev/null 2>&1; then
  if claude --help 2>&1 | grep -q -- "--model <" && claude --help 2>&1 | grep -q -- "-p, --print"; then
    run_one claude "$CLAUDE_MODEL"
  else
    record_unsupported claude "cli lacks --model/-p capabilities"
  fi
else
  record_unsupported claude "claude binary not found"
fi

if command -v codex >/dev/null 2>&1; then
  if codex exec --help 2>&1 | grep -q -- "-m, --model" && codex debug models >/dev/null 2>&1; then
    run_one codex gpt-6.2-sol
  else
    record_unsupported codex "cli lacks exec -m or debug models"
  fi
else
  record_unsupported codex "codex binary not found"
fi

if curl -fsS --max-time 3 "$HEALTH_URL" >/dev/null 2>&1; then
  run_one mindfs haiku --root "$ROOT"
else
  record_unsupported mindfs "health endpoint unreachable"
fi

echo "live smoke completed: dispatched=$dispatched failed=$failed"
if [ "$failed" -ne 0 ]; then
  exit 1
fi