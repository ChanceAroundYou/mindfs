#!/usr/bin/env bash
# 分层测试入口：把「改代码时的快速反馈」与「发布前的全量门禁」分开。
#
# 背景（2026-12-12 实测，4 核本机、缓存已热）：
#   - server/internal/kanban 单包 245 个测试文件 / 1220 个用例，全量约 390s，
#     占 `go test ./...` 的绝大部分。每个用例约 0.3s，几乎全花在建临时任务库 +
#     跑 schema 迁移 + 清理夹具上（init 仅 0.004s），而且包内 0 个 t.Parallel，
#     只能串行。
#   - 其余 39 个测试包串行合计约 150s；go test 按包并行后墙钟约 1-1.5min。
#   - 所以：默认开发反馈不跑 kanban，需要时单独 `make test-kanban`；
#     发布门禁（ship / deploy-all / `make test`）仍跑全量，不在这里降级。
#
# 用法：
#   bash scripts/test.sh fast            # 默认反馈：除慢包外的全部 Go 测试包
#   bash scripts/test.sh kanban          # 只跑 internal/kanban（慢，约 6-7min）
#   bash scripts/test.sh kanban-sharded  # 两个独立进程并行，核对全部顶层用例
#   bash scripts/test.sh changed [BASE]  # 只跑 git 改动波及的包（影响面触发）
#   bash scripts/test.sh full            # 全量 go test ./...（与 make test 等价）
#
# 环境变量：
#   MINDFS_TEST_SLOW_PKGS  逗号分隔的慢包匹配式，默认 internal/kanban
#   GO                     默认 go
set -euo pipefail

ROOT="${MINDFS_ROOT:-$(git rev-parse --show-toplevel)}"
cd "$ROOT"

GO="${GO:-go}"
# 逗号转成正则的 |，方便一次排除多个慢包。
SLOW_RE="${MINDFS_TEST_SLOW_PKGS:-internal/kanban}"
SLOW_RE="${SLOW_RE//,/|}"

log() { printf '[test] %s\n' "$*" >&2; }
die() { printf '[test] ERROR: %s\n' "$*" >&2; exit 1; }

all_pkgs() { "$GO" list ./...; }
slow_pkgs() { all_pkgs | grep -E "$SLOW_RE" || true; }

run_pkgs() {
  local pkgs=("$@")
  if ((${#pkgs[@]} == 0)); then
    log "没有可运行的包"
    return 0
  fi
  log "运行 ${#pkgs[@]} 个包（Go 自带结果缓存，未改的包会 (cached)）"
  "$GO" test "${pkgs[@]}"
}

cmd="${1:-fast}"
case "$cmd" in
  fast)
    mapfile -t pkgs < <(comm -23 <(all_pkgs | sort -u) <(slow_pkgs | sort -u))
    log "慢包已排除（匹配 /$SLOW_RE/），单独跑用 make test-kanban"
    run_pkgs "${pkgs[@]}"
    ;;

  kanban)
    run_pkgs ./server/internal/kanban/
    ;;

  kanban-sharded)
    GO="$GO" exec python3 scripts/test_shards.py
    ;;

  full)
    log "全量 go test ./...（发布门禁用这一档）"
    "$GO" test ./...
    ;;

  changed)
    base="${2:-}"
    if [[ -z "$base" ]]; then
      if git rev-parse --verify -q origin/main >/dev/null 2>&1; then
        base="$(git merge-base HEAD origin/main 2>/dev/null || echo HEAD)"
      else
        base="HEAD"
      fi
    fi

    # 未提交 + 已暂存 + 相对基线已提交 + 未跟踪，全部并起来。
    files="$(
      {
        git diff --name-only "$base" 2>/dev/null || true
        git ls-files --others --exclude-standard 2>/dev/null || true
      } | sort -u
    )"

    if [[ -z "$files" ]]; then
      log "相对 $base 没有改动文件；无需跑测试"
      exit 0
    fi

    # go.mod/go.sum 一变，依赖图就可能整体失效 → 退回全量最稳妥。
    if grep -qxE '(go\.mod|go\.sum)' <<<"$files"; then
      log "go.mod/go.sum 有改动 → 退回全量"
      exec bash "$0" full
    fi

    declare -A dirs=()
    while IFS= read -r f; do
      [[ -z "$f" ]] && continue
      # 只看 Go 源/测试文件；文档、Makefile、脚本的改动不代表任何包。
      case "$f" in *.go) ;; *) continue ;; esac
      d="$(dirname "$f")"
      if [[ "$d" == "." ]]; then
        log "根目录有 Go 文件改动 → 退回全量"
        exec bash "$0" full
      fi
      dirs["./$d"]=1
    done <<<"$files"

    if ((${#dirs[@]} == 0)); then
      log "改动未落在任何 Go 包（仅文档/前端/脚本）；无需跑 Go 测试"
      exit 0
    fi

    mapfile -t dir_pkgs < <(printf '%s\n' "${!dirs[@]}" | sort)

    # 改动目录 → 完整 import path。
    mapfile -t seed < <(printf '%s\n' "${dir_pkgs[@]}" | xargs -r "$GO" list 2>/dev/null | sort -u)
    if ((${#seed[@]} == 0)); then
      log "无法解析改动包 → 退回全量"
      exec bash "$0" full
    fi

    # 反向依赖：只跑改动包会漏掉依赖它的调用方（改共享包时尤其明显）。用 go list 的
    # 传递依赖（.Deps）反查，把「依赖了任一改动包」的本模块包一并纳入。
    deps_out="$("$GO" list -f '{{.ImportPath}} {{join .Deps " "}}' ./... 2>/dev/null)" || true
    if [[ -z "$deps_out" ]]; then
      log "无法解析依赖图 → 退回全量"
      exec bash "$0" full
    fi
    mapfile -t affected < <(
      {
        printf '%s\n' "${seed[@]}"
        awk -v seeds="$(printf '%s ' "${seed[@]}")" '
          BEGIN { n = split(seeds, a, " "); for (i = 1; i <= n; i++) if (a[i] != "") want[a[i]] = 1 }
          { if ($1 in want) next; for (i = 2; i <= NF; i++) if ($i in want) { print $1; next } }
        ' <<<"$deps_out"
      } | sort -u
    )

    # 共享底座（如 fs/config）会牵动大半仓库：逐个挑包已无意义，直接全量更稳妥。
    total="$("$GO" list ./... 2>/dev/null | wc -l)"
    if ((total > 0 && ${#affected[@]} * 2 >= total)); then
      log "反向依赖把影响面扩到 ${#affected[@]}/$total 个包 → 退回全量更稳妥"
      exec bash "$0" full
    fi

    log "相对 $base 受影响包（含反向依赖）："$'\n'"$(printf '  %s\n' "${affected[@]}")"
    run_pkgs "${affected[@]}"
    ;;

  *)
    die "未知档位 '$cmd'（可选：fast | kanban | kanban-sharded | changed | full）"
    ;;
esac
