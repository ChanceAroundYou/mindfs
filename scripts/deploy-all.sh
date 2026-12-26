#!/usr/bin/env bash
# 代码变更收尾：提交 → 推送 → 本机编译安装 → 推送产物到两个 worker 与 Windows 边控端 → 对账。
#
# 角色口径（见 docs/node-roles.md）：本机 controller，pc-wsl/fn worker，pc 与 hasee edge。
# 旧的 role=control / control_sync.role=edge 会在启动时归一，不是第二条轴。
#
# 用法:
#   bash scripts/deploy-all.sh                 # 提交已在 main，直接走推送+部署
#   bash scripts/deploy-all.sh -m "fix: 说明"  # 先把工作区改动提交到 main 再走
#   bash scripts/deploy-all.sh --no-push       # 仅本地构建与分发，不推送源码
#   bash scripts/deploy-all.sh --no-restart    # 所有设备仅安装，不重启
#   bash scripts/deploy-all.sh --no-local-restart # 本机仅安装，远端设备正常重启
#
#   --skip pc-wsl,hasee-wsl,fn,pc,hasee,home   跳过列表中的目标（可重复；windows 代表 pc 和 hasee）
#   --list-targets                    只打印本次目标，不构建或部署
# 环境变量:
#   MINDFS_WIN_NODES   要部署的 Windows 边控端列表（缺省 "pc hasee"）
#   MINDFS_PCWSL_HOST  覆盖 pc-wsl 的 ssh 别名（缺省 pc-wsl，兼容旧 MINDFS_WSL_HOST）
#   MINDFS_CLI_ONLY=1  用 MindFS CLI 检查服务，静态资源按安装文件对账
#
# 分工（见 AGENTS.md）：本机 system 由用户首次迁移，user 接管后自动重启；
# pc-wsl 与 fn 都是 user 单元、**没有源码库**，只接收本机构建好的产物，脚本直接重启它们。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.."; pwd)"
cd "$ROOT"

MESSAGE=""
DO_RESTART=1
LOCAL_RESTART=1
INCLUDE_WSL=1
INCLUDE_HASEEWSL=1
INCLUDE_FN=1
INCLUDE_HOME=1
LIST_TARGETS=0
DO_PUSH=1
read -r -a WIN_TARGETS <<< "${MINDFS_WIN_NODES:-pc hasee}"
WSL_HOST="${MINDFS_PCWSL_HOST:-${MINDFS_WSL_HOST:-pc-wsl}}"
FN_HOST="${MINDFS_FN_HOST:-fn}"
PC_HOST="${MINDFS_PC_HOST:-pc}"
SKIP_LIST=()
STAGE=".mindfs-deploy"   # worker 上的暂存目录（相对 $HOME），装完即删

usage() {
  sed -n '2,16p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
  exit "${1:-0}"
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    -m|--message) MESSAGE="${2:-}"; shift 2 ;;
    --no-push) DO_PUSH=0; shift ;;
    --no-restart) DO_RESTART=0; shift ;;
    --no-local-restart) LOCAL_RESTART=0; shift ;;
    --skip) [[ $# -ge 2 && -n "$2" ]] || { echo "--skip 需要逗号分隔的节点列表" >&2; exit 2; }; SKIP_LIST+=("$2"); shift 2 ;;
    --skip=*) SKIP_LIST+=("${1#--skip=}"); shift ;;
    --skip-pc-wsl) INCLUDE_WSL=0; shift ;;
    --skip-hasee-wsl) INCLUDE_HASEEWSL=0; shift ;;
    --skip-fn) INCLUDE_FN=0; shift ;;
    --skip-windows) WIN_TARGETS=(); shift ;;
    --list-targets) LIST_TARGETS=1; shift ;;
    -h|--help) usage 0 ;;
    *) echo "未知参数: $1" >&2; usage 2 ;;
  esac
done

for skip_group in "${SKIP_LIST[@]}"; do
  [[ -n "$skip_group" && "$skip_group" != ,* && "$skip_group" != *, && "$skip_group" != *,,* ]] || { echo "--skip 列表无效: $skip_group" >&2; exit 2; }
  IFS=, read -r -a skip_nodes <<< "$skip_group"
  for skip_node in "${skip_nodes[@]}"; do
    case "$skip_node" in
      pc-wsl) INCLUDE_WSL=0 ;;
      hasee-wsl) INCLUDE_HASEEWSL=0 ;;
      fn) INCLUDE_FN=0 ;;
      home) INCLUDE_HOME=0 ;;
      pc|hasee|windows)
        kept=()
        for win_node in "${WIN_TARGETS[@]}"; do
          [[ "$skip_node" == windows || "$win_node" == "$skip_node" ]] || kept+=("$win_node")
        done
        WIN_TARGETS=("${kept[@]}") ;;
      *) echo "未知 --skip 目标: $skip_node" >&2; exit 2 ;;
    esac
  done
done

if [[ $LIST_TARGETS == 1 ]]; then
  targets=("${WIN_TARGETS[@]}")
  if [[ $INCLUDE_HOME == 1 ]]; then targets+=(home); fi
  if [[ $INCLUDE_FN == 1 ]]; then targets=(fn "${targets[@]}"); fi
  if [[ $INCLUDE_HASEEWSL == 1 ]]; then targets=(hasee-wsl "${targets[@]}"); fi
  if [[ $INCLUDE_WSL == 1 ]]; then targets=(pc-wsl "${targets[@]}"); fi
  echo "${targets[*]}"
  exit 0
fi

# Go 通过 ~/.local/bin/{go,gofmt} 符号链接可见（.zshenv 首位，非交互 bash 也继承该 PATH），无需再补 PATH。

step() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
ok()   { printf '    \033[32m✓\033[0m %s\n' "$*"; }
warn() { printf '    \033[33m!\033[0m %s\n' "$*"; }
die()  { printf '    \033[31m✗ %s\033[0m\n' "$*" >&2; exit 1; }

# ── 0. 门禁：先确保没在别的分支、没在半截合并里 ──
step "检查仓库状态"
[[ -z "$(git status --porcelain --untracked-files=no -- . | grep -v '^\(..\|UU\|AA\)' || true)" ]] \
  || echo "    (工作区有改动，属正常)"

if [[ -f .git/MERGE_HEAD ]]; then
  die "存在未完成的合并（MERGE_HEAD），先解决冲突"
fi

BRANCH="$(git branch --show-current)"
if [[ "$BRANCH" != "main" ]]; then
  [[ $DO_PUSH == 0 ]] || die "当前在 $BRANCH，不是 main；非 main 部署必须使用 --no-push"
  [[ -z "$(git status --porcelain)" ]] || die "非 main 部署要求工作区干净"
fi
ok "分支 $BRANCH，工作区提交 $(git rev-parse --short HEAD)"

# ── 1. 可选：先提交 ──
if [[ -n "$MESSAGE" ]]; then
  step "提交工作区改动"
  if [[ -z "$(git status --porcelain)" ]]; then
    echo "    (无改动，跳过提交)"
  else
    # 只提交本仓库跟踪的源码，不碰 .mindfs/ 等运行期数据
    # agents.json 是仓库根的源码文件（agent 目录与安装命令都在这），漏了它会让
    # 只改它的提交变成空提交，git commit 非零退出被 set -e 当场打死。
    #
    # 根级的**文档**要逐个点名（`docs/` 只覆盖 docs/ 目录，够不到仓库根）：
    # 漏了 AGENTS.md 时它会被静默留在工作区，版本号因此挂上 `-dirty`（2026-10-07 实测）。
    # release-notes.md 更要留神 —— 历史上整段条目被上游合并冲掉过。
    # cli/ 是发布入口（make build 装的就是 ./cli/cmd，见 startup_config_test.go），
    # 漏了它只改 CLI 的提交会变成空提交、改动静默留在工作区（2026-10-19 实测）。
    # 刻意不含 config.json：那份会被本机改 role/端口，提交等于把本地运行配置推上去。
    git add -A -- web server cli Makefile scripts .claude agents.json docs \
      AGENTS.md README.md README.zh.md release-notes.md 2>/dev/null || git add -A
    git commit -m "$MESSAGE"
    ok "已提交 $(git rev-parse --short HEAD)"
  fi
fi

# ── 2. 门禁：推送前跑测试 ──
step "门禁：Go 测试 + web 类型检查 + web 测试"
( go test ./... ) >/tmp/mindfs-go-test.log 2>&1 \
  || { tail -30 /tmp/mindfs-go-test.log >&2; die "go test 失败，见 /tmp/mindfs-go-test.log"; }
ok "go test 通过"

( cd web && ./node_modules/.bin/tsc --noEmit -p tsconfig.json ) >/tmp/mindfs-tsc.log 2>&1 \
  || { tail -30 /tmp/mindfs-tsc.log >&2; die "tsc 失败，见 /tmp/mindfs-tsc.log"; }
ok "tsc 通过"

( cd web && npm test ) >/tmp/mindfs-web-test.log 2>&1 \
  || { tail -40 /tmp/mindfs-web-test.log >&2; die "web 测试失败，见 /tmp/mindfs-web-test.log"; }
VITEST_COUNT="$(grep -oE 'Tests[[:space:]]+[0-9]+ passed' /tmp/mindfs-web-test.log | tail -1 | grep -oE '[0-9]+' | head -1 || true)"
ok "web 测试通过（Vitest ${VITEST_COUNT:-0} 项通过）"

# fork 定制清单门禁（组号唯一、计划 Scope 已登记、delta 全被覆盖）。
# 它检查的是「已提交」的文件，所以必须放在推送之前：漏登记的定制一旦推到 origin，
# 下游 worker 会先拿到一份没人保护的二进制。
( cd "$ROOT" && go run ./scripts/check-upstream ) >/tmp/mindfs-check-upstream.log 2>&1 \
  || { tail -40 /tmp/mindfs-check-upstream.log >&2; die "check-upstream 失败，见 /tmp/mindfs-check-upstream.log"; }
ok "check-upstream 通过"

# ── 3. 推送 ──
if [[ $DO_PUSH == 1 ]]; then
  step "推送到 origin"
  git push origin main
  ok "已推送 main"
else
  echo '跳过源码推送'
fi

# ── 4. 本机构建 + 安装 ──
step "本机构建并安装"
make build >/tmp/mindfs-build.log 2>&1 || { tail -30 /tmp/mindfs-build.log >&2; die "make build 失败"; }
if [[ $INCLUDE_HOME == 1 ]]; then
  make install >>/tmp/mindfs-build.log 2>&1 || { tail -30 /tmp/mindfs-build.log >&2; die "make install 失败"; }
fi
# 只分发从发布标签派生的构建。归档标签可能带路径分隔符，并曾导致边控静默降级。
VERSION="$(sed -nE 's/.*-X main\.version=([^ "]+).*/\1/p' /tmp/mindfs-build.log | tail -1)"
[[ -n "$VERSION" ]] || die "从构建日志里读不出版本号（/tmp/mindfs-build.log）"
[[ "$VERSION" =~ ^v[0-9]+[.][0-9]+[.][0-9]+(-[0-9]+)?(-[0-9]+-g[0-9a-fA-F]+)?(-dirty)?$ ]] \
  || die "当前构建没有可比较的发布版本，停止分发：$VERSION"
if [[ $INCLUDE_HOME == 1 ]]; then ok "本机已安装 $VERSION"; else ok "已构建 $VERSION（跳过本机安装）"; fi

# `-dirty` 意味着二进制里编进了未提交的代码 —— 四端会带着一份没人能复现的产物跑起来，
# 而版本号看起来照样正常。不阻断（共享工作区里常有别的会话在飞），但必须喊出来。
if [[ "$VERSION" == *-dirty ]]; then
  warn "版本号带 -dirty：$VERSION"
  warn "  二进制里编进了未提交的改动，四端将运行一份无法用 git 复现的产物。"
  warn "  要干净发布：git status 确认后重新提交，或从 HEAD 的干净 worktree 构建。"
fi

# ── 5. worker 端：调用独立部署脚本（各自可单独运行/测试） ──
if [[ $DO_RESTART == 0 ]]; then
  export MINDFS_PCWSL_RESTART=0 MINDFS_HASEEWSL_RESTART=0 MINDFS_FN_RESTART=0
fi
if [[ $INCLUDE_WSL == 1 ]]; then
  step "部署 pc-wsl"
  bash "$ROOT/scripts/deploy-wsl.sh" "$VERSION" || die "pc-wsl 部署失败"
fi

if [[ $INCLUDE_HASEEWSL == 1 ]]; then
  step "部署 hasee-wsl"
  MINDFS_WSL_NODE=hasee-wsl bash "$ROOT/scripts/deploy-wsl.sh" "$VERSION" || die "hasee-wsl 部署失败"
fi

if [[ $INCLUDE_FN == 1 ]]; then
  step "部署 fn"
  bash "$ROOT/scripts/deploy-fn.sh" "$VERSION" || die "fn 部署失败"
fi

step "部署 Windows 边控端"
# pc 与 hasee 共用 scripts/deploy-win.sh，节点由第二个参数区分。
# 想临时只发一台：MINDFS_WIN_NODES=pc bash scripts/deploy-all.sh
# 装不上的节点一律 die —— 「有一台没更新」和「全部更新完」在报告里必须分得清。
for win_node in "${WIN_TARGETS[@]}"; do
  if [[ $DO_RESTART == 0 ]]; then warn "$win_node 更新必须重启，跳过"; continue; fi
  bash "$ROOT/scripts/deploy-win.sh" "$VERSION" "$win_node" || die "$win_node 部署失败"
done

# ── 6. 对账：本机服务的 bundle ──
# pc-wsl 是纯 worker 节点，按设计不提供前端（GET / 是 403，StaticDir 为空），没有 bundle
# 可对 —— 前端只装在本机。这里只报本机那份，并核对它就是刚装进去的那一版。
if [[ $INCLUDE_HOME == 1 ]]; then
step "对账本机服务"
bundle_of() { curl -s -m 20 "$1/" | grep -oE 'assets/index-[A-Za-z0-9_-]+\.js' | head -1 || true; }

LOCAL_BASE="http://127.0.0.1:7331/mindfs"
if [[ "${MINDFS_CLI_ONLY:-0}" == 1 ]]; then
  L_BUNDLE="$(grep -oE 'assets/index-[A-Za-z0-9_-]+\.js' "$HOME/.local/share/mindfs/web/index.html" | head -1 || true)"
else
  L_BUNDLE="$(bundle_of "$LOCAL_BASE")"
fi
INSTALLED_BUNDLE="$(grep -oE 'assets/index-[A-Za-z0-9_-]+\.js' "$ROOT/web/dist/index.html" | head -1 || true)"
if [[ "${MINDFS_CLI_ONLY:-0}" == 1 ]]; then
  echo "    安装文件  ${L_BUNDLE:-<取不到>}"
else
  echo "    本机服务  ${L_BUNDLE:-<取不到>}"
fi
echo "    刚装好的  ${INSTALLED_BUNDLE:-<取不到>}"
if [[ -n "$L_BUNDLE" && "$L_BUNDLE" == "$INSTALLED_BUNDLE" ]]; then
  if [[ "${MINDFS_CLI_ONLY:-0}" == 1 ]]; then ok "安装文件与构建 bundle 一致"; else ok "本机服务的就是刚装的那版 bundle"; fi
else
  echo "    \033[33m! 本机服务的 bundle 与刚装的不一致，刷新页面/稍后重试再确认\033[0m"
fi

fi

# ── 6b. 角色报告：只读各端 /health，异常只告警 ──
# 三角色字符串漂移（旧主控还报 control、worker 漏配）不该让一次发布失败；
# 失败的判据仍然只有门禁与部署步骤。这里只把实际角色打出来供人工核对。
step "角色报告（只告警，不阻断）"
report_role() {
  local name="$1" host="$2" ports="$3" expected="$4" remote_curl="$5" raw role port seen=""
  # ports 是**候选端口列表**而不是单个端口：pc 的计划任务仍带 --addr 0.0.0.0:7332，
  # hasee 用 config 的 7331。写死一个就会有一台永远报「取不到」——
  # 2026-12-07 实测 pc 一直如此，被当成「不影响发布」的噪声忽略掉了。
  # remote_curl 由调用方给：Windows 节点的 ssh 默认 shell 可能是 PowerShell，
  # `curl` 会被别名成 Invoke-WebRequest，-fsS/-m 直接报参数绑定失败（假阴性）；
  # 必须传 `curl.exe`。不在函数里认节点名 —— 加一台 Windows 节点不该改这里。
  # 候选端口逐个试、**按预期角色认领**而不是取第一个响应者：pc 的 7331 是 WSL
  # 端口转发（回的是 pc-wsl 的 worker），先试它就永远认领错实例（2026-12-13 实测）。
  for port in $ports; do
    if [[ "${MINDFS_CLI_ONLY:-0}" == 1 ]]; then
      if [[ "$remote_curl" == curl.exe ]]; then warn "$name: CLI 模式未探测 Windows"; return; fi
      if [[ -n "$host" ]]; then
        raw="$(ssh -o BatchMode=yes -o ConnectTimeout=8 "$host" "MINDFS_ADDR=http://127.0.0.1:${port}/mindfs \$HOME/.local/bin/mindfs status --json" 2>/dev/null || true)"
      else
        raw="$(mindfs status --json 2>/dev/null || true)"
      fi
    elif [[ -n "$host" ]]; then
      raw="$(ssh -o BatchMode=yes -o ConnectTimeout=8 "$host" \
        "$remote_curl -fsS -m 5 http://127.0.0.1:${port}/mindfs/health" 2>/dev/null || true)"
    else
      raw="$(curl -fsS -m 5 "http://127.0.0.1:${port}/mindfs/health" 2>/dev/null || true)"
    fi
    role="$(printf '%s' "$raw" | grep -oE '"role"[[:space:]]*:[[:space:]]*"[^"]+"' \
      | head -1 | sed -E 's/.*"([^"]+)"$/\1/' || true)"
    [[ -z "$role" ]] && continue
    if [[ "$role" == "$expected" ]]; then
      ok "$name: role=$role（端口 $port）"
      return
    fi
    seen="${seen:+$seen, }$role@$port"
  done
  if [[ -n "$seen" ]]; then
    warn "$name: 探到 $seen，预期 $expected（不影响发布）"
  else
    warn "$name: /health.role 取不到（不影响发布）"
  fi
}
if [[ $INCLUDE_HOME == 1 ]]; then report_role "本机" "" "7331" controller curl; fi
if [[ $INCLUDE_WSL == 1 ]]; then report_role "pc-wsl" "$WSL_HOST" "7331" worker curl; fi
if [[ $INCLUDE_HASEEWSL == 1 ]]; then report_role "hasee-wsl" "${MINDFS_HASEEWSL_HOST:-hasee-wsl}" "${MINDFS_HASEEWSL_PORT:-7341}" worker curl; fi
if [[ $INCLUDE_FN == 1 ]]; then report_role "fn" "$FN_HOST" "7331" worker curl; fi
for win_node in "${WIN_TARGETS[@]}"; do
  case "$win_node" in
    pc)    win_host="$PC_HOST" ;;
    hasee) win_host="${MINDFS_HASEE_HOST:-hasee}" ;;
    *)     warn "$win_node: 不在节点表里，跳过角色报告"; continue ;;
  esac
  report_role "$win_node" "$win_host" "7331 7332" edge curl.exe
done

if [[ $INCLUDE_HOME == 1 ]]; then
  step "本机服务接管检查"
  bash "$ROOT/scripts/controller-service.sh" deploy "$LOCAL_RESTART" || die "本机服务核验失败"
fi
if [[ $DO_RESTART == 0 ]]; then
  ok "Linux 安装完成 $VERSION（未重启，未更新 Windows）"
else
  ok "分发完成 $VERSION"
fi
