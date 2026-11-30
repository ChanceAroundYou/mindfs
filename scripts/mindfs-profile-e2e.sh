#!/usr/bin/env bash
# 隔离验收：多 profile 启动、切换、回滚与本地管理面边界。
#
# 铁律：
#   - 只用 mktemp 出来的 XDG_CONFIG_HOME 与 7433 端口，不碰 7331/7332；
#   - 只 kill 本脚本自己启动并记录 PID 的进程，绝不 pkill 线上 mindfs；
#   - 退出时清理临时目录与本脚本进程。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
PORT="${MINDFS_PROFILE_E2E_PORT:-7433}"
BASE="http://127.0.0.1:${PORT}"
TMP="$(mktemp -d -t mindfs-profile-e2e.XXXXXX)"
XDG_CONFIG_HOME="${TMP}/xdg"
CONFIG_DIR="${XDG_CONFIG_HOME}/mindfs"
BIN="${TMP}/mindfs"
BODY="${TMP}/http-body"
PID=""
LOG="${TMP}/mindfs.log"

cleanup() {
  local status=$?
  if [[ -n "${PID}" ]] && kill -0 "${PID}" 2>/dev/null; then
    kill "${PID}" 2>/dev/null || true
    for _ in $(seq 1 50); do
      kill -0 "${PID}" 2>/dev/null || break
      sleep 0.1
    done
    kill -9 "${PID}" 2>/dev/null || true
  fi
  rm -rf "${TMP}"
  exit "${status}"
}
trap cleanup EXIT INT TERM

fail() {
  echo "FAIL: $*" >&2
  echo "---- mindfs log (${LOG}) ----" >&2
  tail -80 "${LOG}" >&2 || true
  exit 1
}

need() {
  command -v "$1" >/dev/null 2>&1 || fail "missing command: $1"
}

http_code() {
  curl -sS -o "${BODY}" -w '%{http_code}' "$@"
}

start_mindfs() {
  : >"${LOG}"
  XDG_CONFIG_HOME="${XDG_CONFIG_HOME}" "${BIN}" --foreground --addr "127.0.0.1:${PORT}" >>"${LOG}" 2>&1 &
  PID=$!
  local i
  for i in $(seq 1 100); do
    if ! kill -0 "${PID}" 2>/dev/null; then
      wait "${PID}" || true
      PID=""
      fail "mindfs exited before becoming ready"
    fi
    if curl -fsS "${BASE}/health" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.1
  done
  fail "mindfs did not become ready on ${BASE}"
}

stop_mindfs() {
  [[ -n "${PID}" ]] || return 0
  kill "${PID}" 2>/dev/null || true
  local i
  for i in $(seq 1 80); do
    if ! kill -0 "${PID}" 2>/dev/null; then
      wait "${PID}" 2>/dev/null || true
      PID=""
      return 0
    fi
    sleep 0.1
  done
  kill -9 "${PID}" 2>/dev/null || true
  wait "${PID}" 2>/dev/null || true
  PID=""
}

restart_mindfs() {
  stop_mindfs
  start_mindfs
}

expect_status_profile() {
  local want="$1"
  local body
  body="$(curl -fsS "${BASE}/local/api/status")" || fail "status endpoint failed"
  python3 - "$want" "$body" <<'PY' || fail "active profile mismatch: want $want, got $body"
import json, sys
want, raw = sys.argv[1], sys.argv[2]
doc = json.loads(raw)
got = doc.get("profile", {}).get("name")
if got != want:
    raise SystemExit(1)
PY
}

# /health 与 /api/node-info 共用角色字段；worker 上 /api/node-info 被控制面
# 前缀拦截（403），所以角色契约只从 /health 读。
expect_health_role() {
  local want="$1"
  local body
  body="$(curl -fsS "${BASE}/health")" || fail "health endpoint failed"
  python3 - "$want" "$body" <<'PY' || fail "health role mismatch: want $want, got $body"
import json, sys
want, raw = sys.argv[1], sys.argv[2]
doc = json.loads(raw)
if doc.get("role") != want:
    raise SystemExit(1)
PY
}

expect_http() {
  local want="$1" path="$2" code
  code="$(http_code "${BASE}${path}")"
  [[ "${code}" == "${want}" ]] || fail "GET ${path}: HTTP ${code}, want ${want}"
}

write_profile() {
  local name="$1" body="$2"
  mkdir -p "${CONFIG_DIR}/profiles/${name}"
  printf '%s\n' "${body}" >"${CONFIG_DIR}/profiles/${name}/config.json"
  chmod 600 "${CONFIG_DIR}/profiles/${name}/config.json"
}

activate() {
  local name="$1"
  local code
  code="$(http_code -X POST "${BASE}/local/api/profiles/activate" \
    -H 'X-MindFS-Local: 1' \
    -H 'Content-Type: application/json' \
    --data "{\"name\":\"${name}\",\"restart\":false}")"
  [[ "${code}" == "200" ]] || fail "activate ${name}: HTTP ${code} $(cat "${BODY}" 2>/dev/null)"
}

need curl
need python3
need go

echo "==> build isolated binary"
(cd "${ROOT}" && go build -o "${BIN}" ./cli/cmd) || fail "build failed"

echo "==> seed three profiles"
mkdir -p "${CONFIG_DIR}/profiles"
write_profile home '{"role":"controller"}'
write_profile worker '{"role":"worker"}'
write_profile edge '{"role":"edge","control_sync":{"enabled":true,"primary_url":"https://127.0.0.1:1"}}'
printf 'home\n' >"${CONFIG_DIR}/active-profile"
chmod 600 "${CONFIG_DIR}/active-profile"

echo "==> start controller profile"
start_mindfs
expect_status_profile home
expect_health_role controller

echo "==> guard: Host evil must be 403"
code="$(http_code "${BASE}/local/api/status" -H 'Host: evil.example.com')"
[[ "${code}" == "403" ]] || fail "Host evil: HTTP ${code}, want 403"

echo "==> guard: write without X-MindFS-Local must be 403"
code="$(http_code -X POST "${BASE}/local/api/restart" -H 'Content-Type: application/json' --data '{"reason":"e2e"}')"
[[ "${code}" == "403" ]] || fail "missing local header: HTTP ${code}, want 403"

echo "==> switch to worker (no automatic restart), restart, verify"
activate worker
restart_mindfs
expect_status_profile worker
expect_health_role worker
expect_http 403 /
expect_http 403 /api/nodes

echo "==> switch to edge (pending pairing), restart, verify"
activate edge
restart_mindfs
expect_status_profile edge
expect_health_role edge

echo "==> switch back to home, restart, verify"
activate home
restart_mindfs
expect_status_profile home
expect_health_role controller

echo "==> corrupt active profile and restart: must roll back"
printf '{ this is not json\n' >"${CONFIG_DIR}/profiles/home/config.json"
restart_mindfs
if [[ -z "${PID}" ]]; then
  fail "mindfs did not start after corrupt profile (expected rollback)"
fi
expect_status_profile edge
active="$(tr -d '[:space:]' <"${CONFIG_DIR}/active-profile")"
[[ "${active}" == "edge" ]] || fail "active-profile = ${active}, want edge after rollback"

echo "==> CLI profile list still works"
XDG_CONFIG_HOME="${XDG_CONFIG_HOME}" "${BIN}" profile list | grep -q 'edge' || fail "profile list missing edge"

echo "PASS: profile e2e (port ${PORT})"