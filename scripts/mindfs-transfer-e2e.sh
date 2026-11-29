#!/usr/bin/env bash
# 主控交接的隔离验收：两段独立场景 controller -> edge 与 controller -> worker。
# 只用临时 XDG_CONFIG_HOME 和备用端口，不碰 7331/7332，也不重启任何线上服务。
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/mindfs-transfer-e2e.XXXXXX")"
BIN="$WORK/mindfs"
HELPER="$WORK/signed.py"
PIDS=()
CONTROLLER_PORT=17431
EDGE_PORT=17432
WORKER_PORT=17433
WORKER_CTRL_PORT=17434
THIRD_PORT=17435
ABORT_TARGET_PORT=17436
ABORT_CTRL_PORT=17437
CONTROL_TOKEN="e2e-control-token-0123456789abcdef"

cleanup() {
  for pid in "${PIDS[@]:-}"; do
    kill "$pid" 2>/dev/null || true
  done
  for port in "$CONTROLLER_PORT" "$EDGE_PORT" "$WORKER_PORT" "$WORKER_CTRL_PORT" "$THIRD_PORT" "$ABORT_TARGET_PORT" "$ABORT_CTRL_PORT"; do
    local pid
    pid="$(python3 "$HELPER" pidport "$port" 2>/dev/null || true)"
    if [[ -n "$pid" ]]; then
      kill "$pid" 2>/dev/null || true
    fi
  done
  if [[ "${KEEP_E2E:-0}" == "1" ]]; then
    echo "e2e artifacts kept at $WORK" >&2
    return
  fi
  rm -rf "$WORK"
}
trap cleanup EXIT

cat >"$HELPER" <<'PY'
import datetime
import hashlib
import hmac
import json
import os
import secrets
import sqlite3
import ssl
import sys
import time
import urllib.error
import urllib.parse
import urllib.request


def signed(method, url, token, instance, body="", mode="body"):
    payload = b""
    data = None
    if mode == "query":
        payload = urllib.parse.urlsplit(url).query.encode()
    elif body:
        payload = body.encode()
        data = payload
    timestamp = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    nonce = secrets.token_hex(16)
    mac = hmac.new(token.encode(), (timestamp + "\n" + nonce + "\n").encode() + payload, hashlib.sha256)
    headers = {
        "Authorization": "Bearer " + token,
        "X-MindFS-Timestamp": timestamp,
        "X-MindFS-Nonce": nonce,
        "X-MindFS-Signature": mac.hexdigest(),
        "X-MindFS-Instance": instance,
        "Content-Type": "application/json",
    }
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=10, context=ssl._create_unverified_context()) as resp:
            return resp.read().decode()
    except urllib.error.HTTPError as err:
        sys.stderr.write("HTTP %d: %s\n" % (err.code, err.read().decode(errors="replace")))
        raise


def signed_request(method, url, token, instance, body="", mode="body"):
    payload = b""
    data = None
    if mode == "query":
        payload = urllib.parse.urlsplit(url).query.encode()
    elif body:
        payload = body.encode()
        data = payload
    timestamp = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    nonce = secrets.token_hex(16)
    mac = hmac.new(token.encode(), (timestamp + "\n" + nonce + "\n").encode() + payload, hashlib.sha256)
    headers = {
        "Authorization": "Bearer " + token,
        "X-MindFS-Timestamp": timestamp,
        "X-MindFS-Nonce": nonce,
        "X-MindFS-Signature": mac.hexdigest(),
        "X-MindFS-Instance": instance,
        "Content-Type": "application/json",
    }
    req = urllib.request.Request(url, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=10, context=ssl._create_unverified_context()) as resp:
            status, content = resp.status, resp.read().decode(errors="replace")
    except urllib.error.HTTPError as err:
        status, content = err.code, err.read().decode(errors="replace")
    print(status)
    print(content)


def wait_url(url):
    deadline = time.time() + 30
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(url, timeout=2, context=ssl._create_unverified_context()) as resp:
                if resp.status < 500:
                    return
        except Exception:
            time.sleep(0.25)
    raise SystemExit("timeout waiting for " + url)


def insert_binding(path, account, controller, instance):
    now = datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="microseconds").replace("+00:00", "Z")
    conn = sqlite3.connect(path, timeout=10)
    deadline = time.time() + 20
    while True:
        try:
            conn.execute(
                "INSERT OR REPLACE INTO controller_bindings(account_id, controller_id, controller_instance_id, generation, lease_expires_at, previous_controller, updated_at) VALUES(?,?,?,?,?,?,?)",
                (account, controller, instance, 1, now, "", now),
            )
            conn.commit()
            break
        except sqlite3.OperationalError as err:
            if "no such table" not in str(err) or time.time() > deadline:
                raise
            time.sleep(0.25)
    conn.close()


def insert_record(path):
    now = datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="microseconds").replace("+00:00", "Z")
    payload = b'{"id":"e2e-node","name":"e2e-node","url":"http://127.0.0.1:1/e2e-node","relay_url":"","instance_id":""}'
    digest = hashlib.sha256(payload).hexdigest()
    conn = sqlite3.connect(path, timeout=10)
    deadline = time.time() + 20
    while True:
        try:
            conn.execute(
                "INSERT OR REPLACE INTO records(domain,key,rev,hash,payload,deleted,updated_at,origin) VALUES(?,?,?,?,?,?,?,?)",
                ("nodes", "http://127.0.0.1:1/e2e-node", 1000, digest, payload, 0, now, "e2e"),
            )
            conn.execute(
                "INSERT OR REPLACE INTO changes(rev,domain,key,hash,payload,deleted,origin,created_at) VALUES(?,?,?,?,?,?,?,?)",
                (1000, "nodes", "e2e-node", digest, payload, 0, "e2e", now),
            )
            conn.commit()
            break
        except sqlite3.OperationalError as err:
            if "no such table" not in str(err) or time.time() > deadline:
                raise
            time.sleep(0.25)
    conn.close()


def bound_accounts(path, instance):
    conn = sqlite3.connect(path, timeout=10)
    try:
        rows = conn.execute("SELECT account_id FROM controller_bindings WHERE controller_instance_id=? ORDER BY account_id", (instance,)).fetchall()
        print(json.dumps([row[0] for row in rows], separators=(",", ":")))
    finally:
        conn.close()


def record_count(path):
    conn = sqlite3.connect(path, timeout=10)
    try:
        print(conn.execute("SELECT COUNT(*) FROM records").fetchone()[0])
    finally:
        conn.close()


def request(method, url, body="", token=""):
    headers = {"Content-Type": "application/json"}
    if token:
        headers["Authorization"] = "Bearer " + token
    req = urllib.request.Request(url, data=body.encode() if body else None, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=10, context=ssl._create_unverified_context()) as resp:
            status, payload = resp.status, resp.read().decode(errors="replace")
    except urllib.error.HTTPError as err:
        status, payload = err.code, err.read().decode(errors="replace")
    print(status)
    print(payload)


def port_pid(port):
    port = int(port)
    inodes = set()
    for path in ("/proc/net/tcp", "/proc/net/tcp6"):
        try:
            with open(path) as fh:
                for line in fh.readlines()[1:]:
                    cols = line.split()
                    if cols[3] != "0A" or int(cols[1].rsplit(":", 1)[1], 16) != port:
                        continue
                    inodes.add(cols[9])
        except FileNotFoundError:
            continue
    if not inodes:
        return ""
    for pid in os.listdir("/proc"):
        if not pid.isdigit():
            continue
        fd_dir = "/proc/%s/fd" % pid
        try:
            for fd in os.listdir(fd_dir):
                try:
                    link = os.readlink(os.path.join(fd_dir, fd))
                except OSError:
                    continue
                if link.startswith("socket:[") and link[8:-1] in inodes:
                    return pid
        except OSError:
            continue
    return ""


cmd = sys.argv[1]
if cmd == "signed":
    sys.stdout.write(signed(sys.argv[2], sys.argv[3], sys.argv[4], sys.argv[5], sys.argv[6] if len(sys.argv) > 6 else "", sys.argv[7] if len(sys.argv) > 7 else "body"))
elif cmd == "wait":
    wait_url(sys.argv[2])
elif cmd == "binding":
    insert_binding(sys.argv[2], sys.argv[3], sys.argv[4], sys.argv[5])
elif cmd == "record":
    insert_record(sys.argv[2])
elif cmd == "count":
    record_count(sys.argv[2])
elif cmd == "accounts":
    bound_accounts(sys.argv[2], sys.argv[3])
elif cmd == "request":
    request(sys.argv[2], sys.argv[3], sys.argv[4] if len(sys.argv) > 4 else "", sys.argv[5] if len(sys.argv) > 5 else "")
elif cmd == "signed_request":
    signed_request(sys.argv[2], sys.argv[3], sys.argv[4], sys.argv[5], sys.argv[6] if len(sys.argv) > 6 else "")
elif cmd == "pidport":
    print(port_pid(sys.argv[2]))
else:
    raise SystemExit("unknown helper command: " + cmd)
PY

cd "$REPO"
go build -o "$BIN" ./cli/cmd

run_scenario() {
  local name="$1" role="$2" target_port="$3" ctrl_port="$4"
  local base="$WORK/$name"
  local ctrl="$base/controller"
  local tgt="$base/target"
  local third="$base/third"
  local third_url="http://127.0.0.1:$THIRD_PORT"
  local third_db="$third/mindfs/control_sync.db"
  local third_conf="$third/mindfs/config.json"
  local ctrl_conf="$ctrl/mindfs/config.json"
  local ctrl_db="$ctrl/mindfs/control_sync.db"
  local ctrl_url="https://127.0.0.1:$ctrl_port"
  local target_url="https://127.0.0.1:$target_port"
  local instance="successor-$role" controller="new-$role-controller"
  for port in "$ctrl_port" "$target_port"; do
    local free_wait=0
    while [[ -n "$(python3 "$HELPER" pidport "$port")" && $free_wait -lt 80 ]]; do
      sleep 0.25; free_wait=$((free_wait + 1))
    done
  done
  mkdir -p "$ctrl/mindfs" "$tgt/mindfs"

  printf '%s\n' "$CONTROL_TOKEN" >"$ctrl/mindfs/control_sync.token"
  cat >"$ctrl_conf" <<JSON
{"role":"controller","node":{"id":"old-controller","name":"old-controller"},"control_sync":{"enabled":true,"role":"primary","instance_id":"old-instance","token_file":"$ctrl/mindfs/control_sync.token"}}
JSON

  XDG_CONFIG_HOME="$ctrl" "$BIN" -serve -foreground -tls -config "$ctrl_conf" -addr "127.0.0.1:$ctrl_port" >"$base/controller.log" 2>&1 &
  PIDS+=("$!")
  python3 "$HELPER" wait "$ctrl_url/health"

  local waited=0
  while [[ ! -f "$ctrl_db" && $waited -lt 40 ]]; do sleep 0.25; waited=$((waited + 1)); done
  python3 "$HELPER" binding "$ctrl_db" u1 old-controller old-instance
  python3 "$HELPER" record "$ctrl_db"

  if [[ "$role" == "worker" ]]; then
    local issued
    issued="$(python3 "$HELPER" signed POST "$ctrl_url/api/enrollment/tokens" "$CONTROL_TOKEN" old-instance '{"instance_id":"'"$instance"'","role":"worker","name":"e2e successor","ttl_hours":24}')"
    local relay_token
    relay_token="$(printf '%s' "$issued" | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])')"
    printf '%s\n' "$relay_token" >"$tgt/mindfs/relay.token"
    cat >"$tgt/mindfs/config.json" <<JSON
{"role":"worker","node":{"id":"$instance","name":"$instance"},"enrollment":{"controller_url":"$ctrl_url","instance_id":"$instance","relay":{"enabled":true,"token_file":"$tgt/mindfs/relay.token","ca_file":"$ctrl/mindfs/cert.pem"}}}
JSON
  else
    printf '%s\n' "$CONTROL_TOKEN" >"$tgt/mindfs/control_sync.token"
    cat >"$tgt/mindfs/config.json" <<JSON
{"role":"edge","node":{"id":"$instance","name":"$instance"},"control_sync":{"enabled":true,"role":"edge","instance_id":"$instance","primary_url":"$ctrl_url","ca_file":"$ctrl/mindfs/cert.pem","token_file":"$tgt/mindfs/control_sync.token"}}
JSON
  fi

  XDG_CONFIG_HOME="$tgt" "$BIN" -serve -foreground -tls -addr "127.0.0.1:$target_port" >"$base/target.log" 2>&1 &
  PIDS+=("$!")
  python3 "$HELPER" wait "$target_url/health"

  if [[ "$role" == "worker" ]]; then
    # 第三边控端：交接前跟随旧主控，交接后只改 primary_url 并人工 adopt，
    # 用来验证新主控的控制面确实可以继续被其他边缘追平。
    mkdir -p "$third/mindfs"
    printf '%s\n' "$CONTROL_TOKEN" >"$third/mindfs/control_sync.token"
    cat >"$third_conf" <<JSON
{"role":"edge","node":{"id":"third-edge","name":"third-edge"},"control_sync":{"enabled":true,"role":"edge","instance_id":"third-edge","primary_url":"$ctrl_url","ca_file":"$ctrl/mindfs/cert.pem","token_file":"$third/mindfs/control_sync.token"}}
JSON
    XDG_CONFIG_HOME="$third" "$BIN" -serve -foreground -addr "127.0.0.1:$THIRD_PORT" >"$base/third.log" 2>&1 &
    PIDS+=("$!")
    python3 "$HELPER" wait "$third_url/health"
    waited=0
    while [[ "$(python3 "$HELPER" count "$third_db" 2>/dev/null || echo 0)" -lt 1 && $waited -lt 80 ]]; do
      sleep 0.25; waited=$((waited + 1))
    done
    if [[ "$(python3 "$HELPER" count "$third_db" 2>/dev/null || echo 0)" -lt 1 ]]; then
      echo "[$name] third edge did not sync records from old controller" >&2
      return 1
    fi
  fi

  local accounts created
  accounts="$(python3 "$HELPER" accounts "$ctrl_db" old-instance)"
  created="$(python3 "$HELPER" signed POST "$ctrl_url/api/control-plane/transfer" "$CONTROL_TOKEN" old-instance '{"to_controller_id":"'"$controller"'","to_instance_id":"'"$instance"'","target_role":"'"$role"'","account_ids":'"$accounts"'}')"
  local transfer_id
  transfer_id="$(printf '%s' "$created" | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')"

  local accept_out="$base/accept.json"
  curl -k -sS -o "$accept_out" -w '%{http_code}' -X POST \
    -H 'X-MindFS-Local: 1' -H 'Content-Type: application/json' \
    -d '{"controller_url":"'"$ctrl_url"'","transfer_id":"'"$transfer_id"'","wait_seconds":30}' \
    "$target_url/local/api/transfer/accept" >"$base/accept.status" &
  local accept_pid=$!

  # Ready 不会把状态改成新的枚举值，仍停在 standby；用控制器访问日志确认目标已经
  # 完成 staging 并报 ready，再推进 commit。
  local ready_seen=0 waited=0
  while [[ $ready_seen -eq 0 && $waited -lt 80 ]]; do
    if grep -q "/api/control-plane/transfer/$transfer_id/ready status=200" "$base/controller.log"; then
      ready_seen=1
      break
    fi
    sleep 0.25; waited=$((waited + 1))
  done
  if [[ $ready_seen -eq 0 ]]; then
    echo "[$name] target never reported ready" >&2
    return 1
  fi
  python3 "$HELPER" signed POST "$ctrl_url/api/control-plane/transfer/$transfer_id/commit" "$CONTROL_TOKEN" old-instance >/dev/null
  wait "$accept_pid"
  local accept_status
  accept_status="$(cat "$base/accept.status")"
  local manual_restart=0
  if [[ "$accept_status" != "200" ]]; then
    echo "[$name] accept HTTP $accept_status: $(cat "$accept_out")" >&2
    return 1
  fi
  if grep -q '"requires_manual":true' "$accept_out"; then
    manual_restart=1
  fi

  local profile
  profile="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["profile"])' "$accept_out")"
  local db="$tgt/mindfs/profiles/$profile/control_sync.db"
  waited=0
  while [[ ! -f "$db" && $waited -lt 40 ]]; do sleep 0.25; waited=$((waited + 1)); done
  python3 - "$db" "$instance" <<'PY'
import sqlite3, sys
conn = sqlite3.connect(sys.argv[1])
rows = conn.execute("SELECT controller_instance_id, generation FROM controller_bindings WHERE account_id='u1'").fetchall()
if rows != [(sys.argv[2], 2)]:
    raise SystemExit("imported binding = %r" % (rows,))
PY

  # 裸跑在部分环境下会被判为 systemd system unit / 无 user bus，RestartSelf 返回
  # ErrManualRestartRequired。这时本地收尾已经完成，用同一个 XDG 目录手工起下一版。
  if [[ $manual_restart -eq 1 ]]; then
    local old_pid
    old_pid="$(python3 "$HELPER" pidport "$target_port")"
    if [[ -n "$old_pid" ]]; then kill "$old_pid" 2>/dev/null || true; fi
    sleep 1
    XDG_CONFIG_HOME="$tgt" "$BIN" -serve -foreground -tls -addr "127.0.0.1:$target_port" >"$base/target-restarted.log" 2>&1 &
    PIDS+=("$!")
  else
    local replaced=""
    waited=0
    while [[ -z "$replaced" && $waited -lt 40 ]]; do
      replaced="$(python3 "$HELPER" pidport "$target_port")"
      sleep 0.25; waited=$((waited + 1))
    done
    if [[ -n "$replaced" ]]; then PIDS+=("$replaced"); fi
  fi
  python3 "$HELPER" wait "$target_url/health"
  waited=0
  while ! curl -kfsS "$target_url/api/node-info" 2>/dev/null | grep -q '"role":"controller"'; do
    sleep 0.25; waited=$((waited + 1))
    if [[ $waited -gt 60 ]]; then echo "[$name] target did not become controller" >&2; return 1; fi
  done
  # 新主控必须真正持有权威：/head 报继任者 instance，且控制面写成功；
  # 同一类写发到旧主控必须被进程级降级挡住。
  local head
  head="$(python3 "$HELPER" signed GET "$target_url/api/control-sync/head" "$CONTROL_TOKEN" "$instance")"
  if ! printf '%s' "$head" | grep -q '"instance_id":"'"$instance"'"'; then
    echo "[$name] new controller head = $head" >&2
    return 1
  fi
  local new_write old_write
  local push_body='{"instance_id":"'"$instance"'","base_rev":0,"changes":[]}'
  new_write="$(python3 "$HELPER" signed_request POST "$target_url/api/control-sync/push" "$CONTROL_TOKEN" "$instance" "$push_body")"
  if [[ "$(printf '%s\n' "$new_write" | head -1)" != "200" ]]; then
    echo "[$name] control-plane write on successor failed: $new_write" >&2
    return 1
  fi
  old_write="$(python3 "$HELPER" signed_request POST "$ctrl_url/api/control-sync/push" "$CONTROL_TOKEN" old-instance "$push_body")"
  if [[ "$(printf '%s\n' "$old_write" | head -1)" != "409" ]] || ! printf '%s' "$old_write" | grep -q 'controller_demoted'; then
    echo "[$name] old controller was not demoted: $old_write" >&2
    return 1
  fi

  if [[ "$role" == "worker" ]]; then
    # 第三边控端先停服、改 primary_url 指向继任者，再人工 adopt_primary；
    # 不重启它或不做这个动作，旧 instance 身份会继续跟随已降级的旧主控。
    local third_pid
    third_pid="$(python3 "$HELPER" pidport "$THIRD_PORT")"
    if [[ -n "$third_pid" ]]; then kill "$third_pid" 2>/dev/null || true; fi
    sleep 1
    # CLI 会把根 config.json 迁移到 profiles/default/config.json 并写 active-profile；
    # 两处都要改，否则重启仍跟随已降级的旧主控。
    while IFS= read -r conf; do
      sed -i "s#$ctrl_url#$target_url#g; s#$ctrl/mindfs/cert.pem#$tgt/mindfs/cert.pem#g" "$conf"
    done < <(find "$third/mindfs" -name config.json -type f)
    XDG_CONFIG_HOME="$third" "$BIN" -serve -foreground -addr "127.0.0.1:$THIRD_PORT" >"$base/third-repointed.log" 2>&1 &
    PIDS+=("$!")
    python3 "$HELPER" wait "$third_url/health"
    local adopt
    adopt="$(python3 "$HELPER" request POST "$third_url/api/control-sync/mode" '{"action":"adopt_primary"}')"
    if [[ "$(printf '%s\n' "$adopt" | head -1)" != "200" ]]; then
      echo "[$name] adopt_primary failed: $adopt" >&2
      return 1
    fi
    local old_count new_count third_count
    new_count="$(python3 "$HELPER" count "$db")"
    waited=0
    while [[ "$(python3 "$HELPER" count "$third_db" 2>/dev/null || echo 0)" != "$new_count" && $waited -lt 80 ]]; do
      sleep 0.25; waited=$((waited + 1))
    done
    old_count="$(python3 "$HELPER" count "$ctrl_db")"
    third_count="$(python3 "$HELPER" count "$third_db")"
    if [[ "$new_count" -lt 1 || "$third_count" != "$new_count" ]]; then
      echo "[$name] record count mismatch: old=$old_count new=$new_count third=$third_count" >&2
      return 1
    fi
  fi

  echo "[$name] OK: profile=$profile instance=$instance generation=2 restarted=true demoted=true"
}

# abort 场景：ready 之后明确 abort，继任者必须清掉 staging，身份一字节不动。
run_abort_scenario() {
  local base="$WORK/abort" ctrl_url="https://127.0.0.1:$ABORT_CTRL_PORT" tgt_url="http://127.0.0.1:$ABORT_TARGET_PORT"
  local ctrl="$base/controller" tgt="$base/target"
  local ctrl_conf="$ctrl/mindfs/config.json" ctrl_db="$ctrl/mindfs/control_sync.db"
  local instance="abort-successor" controller="abort-controller"
  for port in "$ABORT_CTRL_PORT" "$ABORT_TARGET_PORT"; do
    local waited=0
    while [[ -n "$(python3 "$HELPER" pidport "$port")" && $waited -lt 80 ]]; do
      sleep 0.25; waited=$((waited + 1))
    done
  done
  mkdir -p "$ctrl/mindfs" "$tgt/mindfs"
  printf '%s\n' "$CONTROL_TOKEN" >"$ctrl/mindfs/control_sync.token"
  cat >"$ctrl_conf" <<JSON
{"role":"controller","node":{"id":"old-controller","name":"old-controller"},"control_sync":{"enabled":true,"role":"primary","instance_id":"old-instance","token_file":"$ctrl/mindfs/control_sync.token"}}
JSON
  XDG_CONFIG_HOME="$ctrl" "$BIN" -serve -foreground -tls -config "$ctrl_conf" -addr "127.0.0.1:$ABORT_CTRL_PORT" >"$base/controller.log" 2>&1 &
  PIDS+=("$!")
  python3 "$HELPER" wait "$ctrl_url/health"
  waited=0
  while [[ ! -f "$ctrl_db" && $waited -lt 40 ]]; do sleep 0.25; waited=$((waited + 1)); done
  python3 "$HELPER" binding "$ctrl_db" u1 old-controller old-instance

  local issued relay_token
  issued="$(python3 "$HELPER" signed POST "$ctrl_url/api/enrollment/tokens" "$CONTROL_TOKEN" old-instance '{"instance_id":"'"$instance"'","role":"worker","name":"abort successor","ttl_hours":24}')"
  relay_token="$(printf '%s' "$issued" | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])')"
  printf '%s\n' "$relay_token" >"$tgt/mindfs/relay.token"
  cat >"$tgt/mindfs/config.json" <<JSON
{"role":"worker","node":{"id":"$instance","name":"$instance"},"enrollment":{"controller_url":"$ctrl_url","instance_id":"$instance","relay":{"enabled":true,"token_file":"$tgt/mindfs/relay.token","ca_file":"$ctrl/mindfs/cert.pem"}}}
JSON
  local before before_status before_profile
  before="$(sha256sum "$tgt/mindfs/config.json" | cut -d' ' -f1)"
  XDG_CONFIG_HOME="$tgt" "$BIN" -serve -foreground -addr "127.0.0.1:$ABORT_TARGET_PORT" >"$base/target.log" 2>&1 &
  PIDS+=("$!")
  python3 "$HELPER" wait "$tgt_url/health"
  before_status="$(curl -fsS "$tgt_url/local/api/status")"
  before_profile="$(printf '%s' "$before_status" | python3 -c 'import json,sys; print(json.load(sys.stdin)["profile"]["name"])')"

  local accounts created
  accounts="$(python3 "$HELPER" accounts "$ctrl_db" old-instance)"
  created="$(python3 "$HELPER" signed POST "$ctrl_url/api/control-plane/transfer" "$CONTROL_TOKEN" old-instance '{"to_controller_id":"'"$controller"'","to_instance_id":"'"$instance"'","target_role":"worker","account_ids":'"$accounts"'}')"
  local transfer_id
  transfer_id="$(printf '%s' "$created" | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')"
  local accept_out="$base/accept.json"
  curl -k -sS -o "$accept_out" -w '%{http_code}' -X POST \
    -H 'X-MindFS-Local: 1' -H 'Content-Type: application/json' \
    -d '{"controller_url":"'"$ctrl_url"'","transfer_id":"'"$transfer_id"'","wait_seconds":30}' \
    "$tgt_url/local/api/transfer/accept" >"$base/accept.status" &
  local accept_pid=$!
  local ready_seen=0 waited=0
  while [[ $ready_seen -eq 0 && $waited -lt 80 ]]; do
    if grep -q "/api/control-plane/transfer/$transfer_id/ready status=200" "$base/controller.log"; then
      ready_seen=1
      break
    fi
    sleep 0.25; waited=$((waited + 1))
  done
  if [[ $ready_seen -eq 0 ]]; then echo "[abort] target never reported ready" >&2; return 1; fi
  python3 "$HELPER" signed POST "$ctrl_url/api/control-plane/transfer/$transfer_id/abort" "$CONTROL_TOKEN" old-instance '{"reason":"e2e abort"}' >/dev/null
  wait "$accept_pid"
  if [[ "$(cat "$base/accept.status")" != "200" ]]; then
    echo "[abort] accept HTTP $(cat "$base/accept.status"): $(cat "$accept_out")" >&2
    return 1
  fi
  if ! grep -q '"state":"aborted"' "$accept_out"; then
    echo "[abort] accept result = $(cat "$accept_out")" >&2
    return 1
  fi
  local after
  after="$(sha256sum "$tgt/mindfs/config.json" | cut -d' ' -f1)"
  if [[ "$before" != "$after" ]]; then echo "[abort] target config changed" >&2; return 1; fi
  if [[ -e "$tgt/mindfs/profiles/.transfer-manifest.json" ]]; then
    echo "[abort] staging manifest survived abort" >&2
    return 1
  fi
  if compgen -G "$tgt/mindfs/profiles/*/.transfer" >/dev/null; then
    echo "[abort] staging directory survived abort" >&2
    return 1
  fi
  local after_status after_profile after_role
  after_status="$(curl -fsS "$tgt_url/local/api/status")"
  after_profile="$(printf '%s' "$after_status" | python3 -c 'import json,sys; print(json.load(sys.stdin)["profile"]["name"])')"
  after_role="$(printf '%s' "$after_status" | python3 -c 'import json,sys; print(json.load(sys.stdin)["role"])')"
  if [[ "$after_role" != "worker" || "$after_profile" != "$before_profile" ]]; then
    echo "[abort] target identity changed: before=$before_profile after=$after_profile role=$after_role" >&2
    return 1
  fi
  echo "[abort] OK: transfer aborted, identity unchanged, staging cleaned"
}

run_scenario edge edge "$EDGE_PORT" "$CONTROLLER_PORT"
run_scenario worker worker "$WORKER_PORT" "$WORKER_CTRL_PORT"
run_abort_scenario
echo "P4-B isolated e2e passed"
