#!/usr/bin/env bash
# 给 worker 节点签发 relay token，并把 enrollment 配置写进它的有效 profile。
#
# 用法:
#   bash scripts/relay-enroll.sh --node pc-wsl --host pc-wsl [--restart] [--disable-agent-sync]
#
# 前置：本机 controller 在跑，mindfs CLI 支持 node issue-token，
#   nodes.json 里已有同名节点行（instance_id 取该行 ID，避免与同主机名的边控行撞车）。
# 幂等：重跑会重签 token；旧 token 在签发瞬间失效，必须同一次写入新 token 文件。
#
# 环境变量:
#   MINDFS_CONTROLLER_URL        worker 拨号用的主控基址（默认 https://home.xiaokubao.space/mindfs）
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

step "解析节点 $NODE_NAME 的 instance_id"
NODE_JSON="$(mindfs node info "$NODE_NAME" --json)" || die "读取节点失败"
NODE_FIELDS="$(printf '%s' "$NODE_JSON" | python3 -c 'import json,sys; a=json.load(sys.stdin); assert len(a)==1, "节点必须唯一"; n=a[0]; print(n.get("id", "")); print(n.get("role", ""))')" || die "解析节点失败"
NODE_ID="$(printf '%s\n' "$NODE_FIELDS" | sed -n '1p')"
NODE_ROLE="$(printf '%s\n' "$NODE_FIELDS" | sed -n '2p')"
[[ -n "$NODE_ID" && "$NODE_ROLE" == "$ROLE" ]] || die "节点 ID 或角色不匹配"
[[ -z "$INSTANCE_ID" || "$INSTANCE_ID" == "$NODE_ID" ]] || die "指定 instance-id 与节点 ID 不同"
INSTANCE_ID="$NODE_ID"

step "从主控签发 relay token"
umask 077
mkdir -p "${XDG_DATA_HOME:-$HOME/.local/share}/mindfs"
PRIVATE_DIR="$(mktemp -d "${XDG_DATA_HOME:-$HOME/.local/share}/mindfs/relay-enroll.XXXXXXXX")"
trap 'printf "relay 材料保留在 %s；确认接入后按需处理\n" "$PRIVATE_DIR" >&2' EXIT
TOKEN_FILE="$PRIVATE_DIR/relay.token"
PAYLOAD_FILE="$PRIVATE_DIR/payload.json"
mindfs node issue-token "$NODE_NAME" --out "$TOKEN_FILE" --ttl-hours "$TTL_HOURS" || die "签发 relay token 失败"
python3 - "$TOKEN_FILE" "$INSTANCE_ID" "$ROLE" "$NODE_NAME" "$CONTROLLER_URL" "$DISABLE_AGENT_SYNC" "$PAYLOAD_FILE" <<'PYCODE'
import json, sys
(token_path, instance_id, role, name, controller_url, disable_sync, out_path) = sys.argv[1:]
with open(token_path) as f:
    token = f.read().strip()
if not token:
    sys.exit("relay token 为空")
with open(out_path, "w") as f:
    json.dump({"token": token, "instance_id": instance_id, "role": role, "name": name,
               "controller_url": controller_url, "disable_agent_sync": disable_sync == "1"}, f)
PYCODE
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
  if mindfs node online "$NODE_NAME" >/dev/null 2>&1; then
    ok "relay/$NODE_NAME 已连接"
    exit 0
  fi
  sleep 2
done
die "40 秒内 relay/$NODE_NAME/health 仍不可达；检查 $HOST 的 mindfs 日志与主控 /api/control-sync/status"