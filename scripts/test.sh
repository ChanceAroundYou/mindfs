#!/usr/bin/env bash
# 分层测试入口：把「改代码时的快速反馈」与「发布前的全量门禁」分开。
#
# mindfs 覆盖项目主控与工作流，对应 Go 包 server/internal/mindfs。
# 用法：
#   bash scripts/test.sh fast            # 默认反馈：除慢包外的全部 Go 测试包
#   bash scripts/test.sh mindfs          # 项目主控与工作流
#   bash scripts/test.sh mindfs-sharded  # 按 CPU 容量分组，核对全部顶层用例
#   bash scripts/test.sh changed [BASE]  # 只跑 git 改动波及的包（影响面触发）
#   bash scripts/test.sh full            # 完整 Go 门禁：常规包与 MindFS 分片并行
#
# 环境变量：
#   MINDFS_TEST_SLOW_PKGS  逗号分隔的慢包匹配式，默认 internal/mindfs
#   GO                     默认 go
set -euo pipefail

ROOT="${MINDFS_ROOT:-$(git rev-parse --show-toplevel)}"
cd "$ROOT"

GO="${GO:-go}"
# 逗号转成正则的 |，方便一次排除多个慢包。
SLOW_RE="${MINDFS_TEST_SLOW_PKGS:-internal/mindfs}"
SLOW_RE="${SLOW_RE//,/|}"

log() { printf '[test] %s\n' "$*" >&2; }
die() { printf '[test] ERROR: %s\n' "$*" >&2; exit 1; }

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
    # 命令替换保留 go list 的退出码，不能把不完整的包列表当成功。
    all="$("$GO" list ./...)"
    [[ -n "$all" ]] || die "go list 没有返回任何包"
    pkgs=()
    while IFS= read -r pkg; do
      if [[ "$pkg" =~ $SLOW_RE ]]; then
        continue
      elif (( $? == 2 )); then
        die "无效的慢包匹配式 /$SLOW_RE/"
      fi
      pkgs+=("$pkg")
    done <<<"$all"
    log "慢包已排除（匹配 /$SLOW_RE/），mindfs 项目工作流可用 make test-mindfs 单独跑"
    run_pkgs "${pkgs[@]}"
    ;;

  mindfs)
    run_pkgs ./server/internal/mindfs/
    ;;

  mindfs-sharded)
    GO="$GO" exec python3 scripts/test_mindfs.py
    ;;

  full)
    log "全量 Go 门禁：常规包与 MindFS 工作流包分组并行"
    GO="$GO" python3 scripts/test_mindfs.py full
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

    # 重命名必须同时检查新旧路径，防止业务文件改名为 *_test.go 时漏掉调用方。
    tracked="$(git diff --no-renames --name-only "$base" --)" || die "无法获取相对 $base 的改动"
    untracked="$(git ls-files --others --exclude-standard)" || die "无法获取未跟踪文件"
    files="$(printf '%s\n' "$tracked" "$untracked" | sort -u)"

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
    tests_only=1
    while IFS= read -r f; do
      [[ -z "$f" ]] && continue
      # 只看 Go 源/测试文件；文档、Makefile、脚本的改动不代表任何包。
      case "$f" in
        *_test.go) ;;
        *.go) tests_only=0 ;;
        *) continue ;;
      esac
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
    if ! seed="$("$GO" list "${dir_pkgs[@]}" 2>/dev/null)" || [[ -z "$seed" ]]; then
      log "无法解析改动包 → 退回全量"
      exec bash "$0" full
    fi

    # Go 不把 *_test.go 编进被其他包导入的库。混合改动仍查完整依赖图。
    if ((tests_only)); then
      mapfile -t pkgs <<<"$seed"
      run_pkgs "${pkgs[@]}"
      exit 0
    fi

    # 反向依赖：只跑改动包会漏掉依赖它的调用方（改共享包时尤其明显）。用 go list 的
    # 传递依赖（.Deps）反查，把「依赖了任一改动包」的本模块包一并纳入。
    if ! deps_out="$("$GO" list -f '{{.ImportPath}} {{join .Deps " "}}' ./... 2>/dev/null)" || [[ -z "$deps_out" ]]; then
      log "无法解析依赖图 → 退回全量"
      exec bash "$0" full
    fi
    mapfile -t affected < <(
      {
        printf '%s\n' "$seed"
        awk -v seeds="$seed" '
          BEGIN { n = split(seeds, a, "\n"); for (i = 1; i <= n; i++) if (a[i] != "") want[a[i]] = 1 }
          { if ($1 in want) next; for (i = 2; i <= NF; i++) if ($i in want) { print $1; next } }
        ' <<<"$deps_out"
      } | sort -u
    )

    # 共享底座（如 fs/config）会牵动大半仓库：逐个挑包已无意义，直接全量更稳妥。
    total="$(wc -l <<<"$deps_out")"
    if ((total > 0 && ${#affected[@]} * 2 >= total)); then
      log "反向依赖把影响面扩到 ${#affected[@]}/$total 个包 → 退回全量更稳妥"
      exec bash "$0" full
    fi

    log "相对 $base 受影响包（含反向依赖）："$'\n'"$(printf '  %s\n' "${affected[@]}")"
    run_pkgs "${affected[@]}"
    ;;

  *)
    die "未知档位 '$cmd'（可选：fast | mindfs | mindfs-sharded | changed | full）"
    ;;
esac
