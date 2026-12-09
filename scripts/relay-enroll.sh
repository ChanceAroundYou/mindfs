#!/usr/bin/env bash
# 给 worker 节点签发 relay token，并把 enrollment 配置写进它的有效 profile。
#
# 用法:
#   bash scripts/relay-enroll.sh --node pc-wsl --host pc-wsl [--restart] [--disable-agent-sync]
#
# 前置：本机 controller 在跑（默认 http://127.0.0.1:7331），控制面 token 可读，
#   nodes.json 里已有同名节点行（instance_id 取该行 ID，避免与同主机名的边控行撞车）。
# 幂等：重跑会重签 token；旧 token 在签发瞬间失效，必须同一次写入新 token 文件。
#
# 环境变量:
#   MINDFS_CONTROLLER_URL        worker 拨号用的主控基址（默认 https://home.xiaokubao.space/mindfs）
#   MINDFS_CONTROLLER_LOCAL_URL  本机签发 token 的基址（默认 http://127.0.0.1:7331/mindfs）
#   MINDFS_RELAY_TTL_HOURS       token 有效期（默认 720，即上限 30 天）
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.."; pwd)"
cd "$ROOT"

NODE_NAME=""
HOST=""
INSTANCE_ID=""
ROLE="worker"
RESTART=0
NO_WAIT=0
DISABLE_AGENT_SYNC=0
CONTROLLER_URL="${MINDFS_CONTROLLER_URL:-https://home.xiaokubao.space/mindfs}"
CONTROLLER_LOCAL_URL="${MINDFS_CONTROLLER_LOCAL_URL:-http://127.0.0.1:7331/mindfs}"
TTL_HOURS="${MINDFS_RELAY_TTL_HOURS:-720}"

step() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
ok()   { printf '    \033[32m✓\033[0m %s\n' "$*"; }
die()  { printf '    \033[31m✗ %s\033[0m\n' "$*" >&2; exit 1; }

while [[ $# -gt 0 ]]; do
  case "$1" in
    --node) NODE_NAME="${2:-}"; shift 2 ;;
    --host) HOST="${2:-}"; shift 2 ;;
    --instance-id) INSTANCE_ID="${2:-}"; shift 2 ;;
    --role) ROLE="${2:-}"; shift 2 ;;
    --controller-url) CONTROLLER_URL="${2:-}"; shift 2 ;;
    --restart) RESTART=1; shift ;;
    --no-wait) NO_WAIT=1; shift ;;
    --disable-agent-sync) DISABLE_AGENT_SYNC=1; shift ;;
    -h|--help) sed -n '2,20p' "$0"; exit 0 ;;
    *) die "未知参数：$1" ;;
  esac
done

[[ -n "$NODE_NAME" ]] || die "缺少 --node（节点表里的名字，也是 relay 名）"
[[ -n "$HOST" ]] || die "缺少 --host（ssh 别名）"
[[ "$ROLE" == "worker" || "$ROLE" == "edge" ]] || die "--role 只支持 worker / edge"

CFG_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/mindfs"

# 控制面 token：优先当前 profile 的 token，其次旧布局的根目录 token。
TOKEN_PATH=""
if [[ -f "$CFG_DIR/active-profile" ]]; then
  active="$(tr -d '[:space:]' < "$CFG_DIR/active-profile")"
  if [[ -n "$active" && -f "$CFG_DIR/profiles/$active/control_sync.token" ]]; then
    TOKEN_PATH="$CFG_DIR/profiles/$active/control_sync.token"
  fi
fi
if [[ -z "$TOKEN_PATH" && -f "$CFG_DIR/control_sync.token" ]]; then
  TOKEN_PATH="$CFG_DIR/control_sync.token"
fi
[[ -n "$TOKEN_PATH" ]] || die "找不到控制面 token（$CFG_DIR/control_sync.token）；relay token 只能由 controller 签发"

NODES_FILE="$CFG_DIR/nodes.json"
[[ -f "$NODES_FILE" ]] || die "找不到节点表：$NODES_FILE"

step "解析节点 $NODE_NAME 的 instance_id"
if [[ -z "$INSTANCE_ID" ]]; then
  INSTANCE_ID="$(python3 - "$NODES_FILE" "$NODE_NAME" <<'PY'
import json, sys
rows = json.load(open(sys.argv[1]))
name = sys.argv[2]
matched = [r for r in rows if (r.get("name") or "").strip() == name]
if len(matched) != 1:
    sys.exit("节点表里名为 %r 的行有 %d 条，无法确定 instance_id" % (name, len(matched)))
row = matched[0]
# 行 ID 是该节点的稳定标识；instanceId 可能被主机名派生值占用（例如 pc-wsl 与 pc 共用 "pc"）。
print((row.get("id") or "").strip())
PY
)" || die "解析 instance_id 失败"
fi
[[ -n "$INSTANCE_ID" ]] || die "节点行没有 id，无法作为 instance_id"

step "从主控签发 relay token"
PAYLOAD_FILE="$(mktemp)"
trap 'rm -f "$PAYLOAD_FILE"' EXIT
python3 - "$TOKEN_PATH" "$CONTROLLER_LOCAL_URL" "$INSTANCE_ID" "$ROLE" "$NODE_NAME" "$TTL_HOURS" "$CONTROLLER_URL" "$DISABLE_AGENT_SYNC" "$PAYLOAD_FILE" <<'PY' || die "签发 relay token 失败"
import hashlib, hmac, json, secrets, sys, time, urllib.error, urllib.request

(token_path, base, instance_id, role, name, ttl_hours,
 controller_url, disable_sync, out_path) = sys.argv[1:10]
token = open(token_path).read().strip()
body = json.dumps({
    "instance_id": instance_id,
    "role": role,
    "name": name,
    "ttl_hours": int(ttl_hours),
}, separators=(",", ":")).encode()
timestamp = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
nonce = secrets.token_hex(16)
signature = hmac.new(
    token.encode(), timestamp.encode() + b"\n" + nonce.encode() + b"\n" + body, hashlib.sha256
).hexdigest()
req = urllib.request.Request(
    base.rstrip("/") + "/api/enrollment/tokens",
    data=body,
    method="POST",
    headers={
        "Authorization": "Bearer " + token,
        "X-MindFS-Instance": "relay-enroll",
        "X-MindFS-Timestamp": timestamp,
        "X-MindFS-Nonce": nonce,
        "X-MindFS-Signature": signature,
        "Content-Type": "application/json",
    },
)
try:
    with urllib.request.urlopen(req, timeout=15) as resp:
        issued = json.load(resp)
except urllib.error.HTTPError as e:
    sys.exit("HTTP %d: %s" % (e.code, e.read().decode(errors="replace")))
except urllib.error.URLError as e:
    sys.exit("连接主控失败：%s" % e)

plain = (issued.get("token") or "").strip()
if not plain:
    sys.exit("主控响应里没有 token：%r" % issued)
json.dump({
    "token": plain,
    "instance_id": instance_id,
    "role": role,
    "name": name,
    "controller_url": controller_url,
    "disable_agent_sync": disable_sync == "1",
}, open(out_path, "w"))
PY
ok "已签发（instance=$INSTANCE_ID name=$NODE_NAME ttl=${TTL_HOURS}h）"

step "写入 $HOST 的 enrollment 配置"
REMOTE_SCRIPT="$(cat <<'REMOTE'
set -euo pipefail
PAYLOAD_FILE="$(mktemp)"
trap 'rm -f "$PAYLOAD_FILE"' EXIT
chmod 600 "$PAYLOAD_FILE"
cat > "$PAYLOAD_FILE"
python3 - "$PAYLOAD_FILE" <<'PY'
import json, os, shutil, sys, time

payload = json.load(open(sys.argv[1]))

home = os.path.expanduser("~")
cfg_dir = os.path.join(os.environ.get("XDG_CONFIG_HOME") or os.path.join(home, ".config"), "mindfs")
active = ""
active_file = os.path.join(cfg_dir, "active-profile")
if os.path.exists(active_file):
    active = open(active_file).read().strip()
candidates = []
if active:
    candidates.append(os.path.join(cfg_dir, "profiles", active, "config.json"))
candidates.append(os.path.join(cfg_dir, "config.json"))
cfg = next((p for p in candidates if os.path.exists(p)), "")
if not cfg:
    sys.exit("找不到有效 config.json（active-profile=%r）" % active)

doc = json.load(open(cfg))
role = (doc.get("role") or "").strip().lower()
if role not in ("worker", "edge"):
    sys.exit("节点角色是 %r，enrollment.relay 只适用于 worker/edge" % role)

token_file = os.path.join(os.path.dirname(cfg), "relay.token")
en = doc.setdefault("enrollment", {})
en["controller_url"] = payload["controller_url"]
en["instance_id"] = payload["instance_id"]
en["role"] = payload["role"]
relay = en.setdefault("relay", {})
relay["enabled"] = True
relay["name"] = payload["name"]
relay["token_file"] = token_file
if payload.get("disable_agent_sync"):
    doc.setdefault("agent_config_sync", {})["enabled"] = False

backup = cfg + ".bak-relay-" + time.strftime("%Y%m%d-%H%M%S")
shutil.copy2(cfg, backup)
tmp = cfg + ".tmp"
with open(tmp, "w") as f:
    json.dump(doc, f, indent=2)
    f.write("\n")
os.replace(tmp, cfg)
os.chmod(cfg, 0o600)

fd = os.open(token_file, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
os.write(fd, (payload["token"] + "\n").encode())
os.close(fd)
print("config=%s token=%s backup=%s" % (cfg, token_file, backup))
PY
REMOTE
)"

cat "$PAYLOAD_FILE" | ssh -o BatchMode=yes -o ConnectTimeout=10 "$HOST" "$REMOTE_SCRIPT" \
  || die "写入 $HOST 失败"
ok "配置与 token 已写入"

if [[ "$RESTART" == "1" ]]; then
  step "重启 $HOST 的 mindfs"
  ssh -o BatchMode=yes -o ConnectTimeout=10 "$HOST" \
    'systemctl --user restart mindfs && sleep 2 && systemctl --user is-active --quiet mindfs' \
    || die "$HOST 重启后不是 active，用 journalctl --user -u mindfs 查原因"
  ok "$HOST 已重启"
fi

if [[ "$NO_WAIT" == "1" ]]; then
  ok "已写入；等调用方重启后再验证 relay"
  exit 0
fi

step "等待主控登记 $NODE_NAME"
for _ in $(seq 1 20); do
  if curl -fsS --max-time 5 "$CONTROLLER_URL/relay/$NODE_NAME/health" >/dev/null 2>&1; then
    ok "relay/$NODE_NAME/health 可达"
    exit 0
  fi
  sleep 2
done
die "40 秒内 relay/$NODE_NAME/health 仍不可达；检查 $HOST 的 mindfs 日志与主控 /api/control-sync/status"