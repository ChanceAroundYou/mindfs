#!/usr/bin/env bash
# 隔离验收：worker 用独立 relay token 拨 controller，验证 /relay/<name> 的业务面与边界。
#
# 铁律：
#   - 全部端口选 7441/7442（避开线上 7331/7332），HOME 与 XDG_CONFIG_HOME 都指向 mktemp；
#   - 只 kill 本脚本自己记录 PID 的进程，绝不 pkill 线上 mindfs；
#   - 退出清理临时目录与自身子进程；不碰生产配置。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORK="$(mktemp -d)"
PIDS=()
cleanup() {
  for pid in "${PIDS[@]:-}"; do
    if [[ -n "${pid}" ]] && kill -0 "${pid}" 2>/dev/null; then
      kill "${pid}" 2>/dev/null || true
      wait "${pid}" 2>/dev/null || true
    fi
  done
  rm -rf "${WORK}"
}
trap cleanup EXIT INT TERM

fail() { echo "FAIL: $*" >&2; exit 1; }

CTRL_PORT=7441
WORKER_PORT=7442
if curl -sS --max-time 1 "http://127.0.0.1:${CTRL_PORT}/health" >/dev/null 2>&1 ||
   curl -sS --max-time 1 "http://127.0.0.1:${WORKER_PORT}/health" >/dev/null 2>&1; then
  echo "FAIL: test ports ${CTRL_PORT}/${WORKER_PORT} already in use" >&2
  exit 1
fi
CTRL_HOME="${WORK}/home-ctrl"
WORKER_HOME="${WORK}/home-worker"
mkdir -p "${CTRL_HOME}" "${WORKER_HOME}/xdg" "${CTRL_HOME}/xdg"
echo "==> building binary"
(cd "${ROOT}" && go build -o "${WORK}/mindfs" ./cli/cmd)

echo "==> generating throwaway TLS certificate"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 \
  -subj "/CN=localhost" \
  -addext "subjectAltName=IP:127.0.0.1,DNS:localhost" \
  -addext "basicConstraints=critical,CA:TRUE" \
  -addext "keyUsage=critical,keyCertSign,digitalSignature" \
  -keyout "${WORK}/tls.key" -out "${WORK}/tls.crt" >/dev/null 2>&1
chmod 600 "${WORK}/tls.key"

CONTROL_TOKEN="e2e-control-token"
cat >"${WORK}/controller.json" <<EOF
{
  "addr": "127.0.0.1:${CTRL_PORT}",
  "tls": true,
  "cert": "${WORK}/tls.crt",
  "key": "${WORK}/tls.key",
  "role": "controller",
  "node": {"id": "e2e-controller", "name": "e2e-controller"},
  "control_sync": {
    "enabled": true,
    "role": "primary",
    "token_file": "${WORK}/control.token"
  }
}
EOF
printf '%s\n' "${CONTROL_TOKEN}" >"${WORK}/control.token"
chmod 600 "${WORK}/control.token"

start_instance() {
  local mode="$1" home="$2" cfg="$3" port="$4"
  HOME="${home}" XDG_CONFIG_HOME="${home}/xdg" "${WORK}/mindfs" --foreground -config "${cfg}" \
    >"${WORK}/${mode}.log" 2>&1 &
  local pid=$!
  PIDS+=("${pid}")
  for _ in $(seq 1 100); do
    if ! kill -0 "${pid}" 2>/dev/null; then
      fail "${mode} exited early; log: $(tail -20 "${WORK}/${mode}.log")"
    fi
    if [[ "${mode}" == "ctrl" ]]; then
      if curl -ksS --max-time 1 "https://127.0.0.1:${port}/health" 2>/dev/null | grep -q .; then return 0; fi
    else
      if curl -sS --max-time 1 "http://127.0.0.1:${port}/health" 2>/dev/null | grep -q .; then return 0; fi
    fi
    sleep 0.1
  done
  fail "${mode} not healthy; log: $(tail -30 "${WORK}/${mode}.log")"
}

# 用与 controlsync 完全相同的 HMAC 形状签名；POST 签 body，GET/DELETE 签查询串。
signed_request() {
  local method="$1" url="$2" token="$3" body="${4:-}"
  python3 - "$method" "$url" "$token" "$body" <<'PY'
import datetime, hashlib, hmac, ssl, sys, urllib.request, urllib.error
method, url, token, body = sys.argv[1:5]
raw = body.encode()
if not raw:
    raw = url.split('?', 1)[1].encode() if '?' in url else b''
timestamp = datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')
nonce = hashlib.sha256((timestamp + url + token).encode()).hexdigest()[:32]
sig = hmac.new(token.encode(), timestamp.encode() + b'\n' + nonce.encode() + b'\n' + raw, hashlib.sha256).hexdigest()
req = urllib.request.Request(url, data=body.encode() if body else None, method=method)
req.add_header('Authorization', 'Bearer ' + token)
req.add_header('X-MindFS-Timestamp', timestamp)
req.add_header('X-MindFS-Nonce', nonce)
req.add_header('X-MindFS-Signature', sig)
if body:
    req.add_header('Content-Type', 'application/json')
ctx = ssl._create_unverified_context()
try:
    with urllib.request.urlopen(req, context=ctx, timeout=5) as resp:
        print(resp.status)
        print(resp.read().decode())
except urllib.error.HTTPError as e:
    print(e.code)
    print(e.read().decode())
PY
}

status_of() {
  local output="$1"
  head -1 <<<"${output}" | tr -d '\r'
}

start_instance ctrl "${CTRL_HOME}" "${WORK}/controller.json" "${CTRL_PORT}"

echo "==> issuing one-time relay token on controller"
ISSUE="$(signed_request POST "https://127.0.0.1:${CTRL_PORT}/api/enrollment/tokens" "${CONTROL_TOKEN}" \
  '{"instance_id":"worker-e2e","role":"worker","name":"worker-e2e","ttl_hours":1}')"
[[ "$(status_of "${ISSUE}")" == "201" ]] || fail "issue failed: ${ISSUE}"
RELAY_TOKEN="$(tail -n +2 <<<"${ISSUE}" | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])')"
[[ -n "${RELAY_TOKEN}" ]] || fail "empty relay token"
printf '%s\n' "${RELAY_TOKEN}" >"${WORK}/worker.relay.token"
chmod 600 "${WORK}/worker.relay.token"

cat >"${WORK}/worker.json" <<EOF
{
  "addr": "127.0.0.1:${WORKER_PORT}",
  "role": "worker",
  "node": {"id": "worker-e2e", "name": "worker-e2e"},
  "enrollment": {
    "controller_url": "https://127.0.0.1:${CTRL_PORT}",
    "instance_id": "worker-e2e",
    "role": "worker",
    "relay": {
      "enabled": true,
      "name": "worker-e2e",
      "token_file": "${WORK}/worker.relay.token",
      "ca_file": "${WORK}/tls.crt"
    }
  }
}
EOF
start_instance worker "${WORKER_HOME}" "${WORK}/worker.json" "${WORKER_PORT}"

BASE="https://127.0.0.1:${CTRL_PORT}/relay/worker-e2e"
echo "==> waiting for worker tunnel"
ok=0
for _ in $(seq 1 100); do
  code="$(curl -ksS -o /dev/null -w '%{http_code}' --max-time 2 "${BASE}/api/dirs" 2>/dev/null || true)"
  if [[ "${code}" == "200" ]]; then ok=1; break; fi
  sleep 0.1
done
[[ "${ok}" == "1" ]] || fail "worker relay never answered /api/dirs; ctrl log: $(tail -30 "${WORK}/ctrl.log"); worker log: $(tail -30 "${WORK}/worker.log")"

echo "==> /relay/<name>/api/dirs -> 200"
code="$(curl -ksS -o /dev/null -w '%{http_code}' --max-time 5 "${BASE}/api/dirs")"
[[ "${code}" == "200" ]] || fail "/api/dirs status ${code}"

echo "==> /relay/<name>/api/nodes -> 403"
code="$(curl -ksS -o /dev/null -w '%{http_code}' --max-time 5 "${BASE}/api/nodes")"
[[ "${code}" == "403" ]] || fail "/api/nodes status ${code}"

echo "==> /relay/<name>/ws -> 101"
ws_headers="$(curl -ksS -i --http1.1 --max-time 3 --no-buffer \
  -H 'Connection: Upgrade' -H 'Upgrade: websocket' \
  -H 'Sec-WebSocket-Version: 13' -H 'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==' \
  "${BASE}/ws?client_id=e2e" 2>/dev/null || true)"
grep -qi '101 Switching Protocols' <<<"${ws_headers}" || fail "ws upgrade failed: $(head -8 <<<"${ws_headers}") ctrl=$(tail -20 "${WORK}/ctrl.log") worker=$(tail -20 "${WORK}/worker.log")"

echo "==> /relay/<name>/local/api/status -> 404 (local management never relayed)"
code="$(curl -ksS -o /dev/null -w '%{http_code}' --max-time 5 "${BASE}/local/api/status")"
[[ "${code}" == "404" ]] || fail "local path status ${code}"

echo "==> relay token cannot push control plane"
PUSH="$(signed_request POST "https://127.0.0.1:${CTRL_PORT}/api/control-sync/push" "${RELAY_TOKEN}" '{}')"
[[ "$(status_of "${PUSH}")" == "401" ]] || fail "relay token push status: ${PUSH}"

echo "==> worker cannot issue enrollment tokens"
code="$(curl -sS -o /dev/null -w '%{http_code}' --max-time 5 "http://127.0.0.1:${WORKER_PORT}/api/enrollment/tokens")"
[[ "${code}" == "403" ]] || fail "worker enrollment status ${code}"

echo "==> token metadata omits the plaintext"
LIST="$(signed_request GET "https://127.0.0.1:${CTRL_PORT}/api/enrollment/tokens" "${CONTROL_TOKEN}")"
[[ "$(status_of "${LIST}")" == "200" ]] || fail "list failed: ${LIST}"
if tail -n +2 <<<"${LIST}" | grep -q "${RELAY_TOKEN}"; then fail "list leaked plaintext token"; fi

echo "PASS: worker relay e2e (controller ${CTRL_PORT}, worker ${WORKER_PORT})"
