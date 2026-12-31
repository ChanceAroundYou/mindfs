#!/usr/bin/env bash
# Router 生命周期 S0–S12 关键验收集合（迁移演练、旅程场景、权威/并发/故障回放、工具与 CLI 面，
# 外加计划 §20.3 要求的前端类型检查与 Vitest）。
# 全量 go test ./... 仍由收尾门禁执行；本脚本提供可复跑的定点验收证据。
# 只跑本地验证：除临时目录里的隔离实例外不起服务，不碰线上节点配置与生产数据。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

LOG_DIR="$(mktemp -d "${TMPDIR:-/tmp}/mindfs-router-s12.XXXXXX")"
cleanup() {
  if [[ "${KEEP_LOGS:-0}" == "1" ]]; then
    echo "logs kept at $LOG_DIR"
  else
    rm -rf "$LOG_DIR"
  fi
}
trap cleanup EXIT

run_step() {
  local name="$1"
  shift
  local log="$LOG_DIR/$name.log"
  echo "[s12] $name"
  if ! "$@" >"$log" 2>&1; then
    echo "[s12] FAILED: $name (log: $log)" >&2
    tail -n 80 "$log" >&2
    KEEP_LOGS=1
    exit 1
  fi
  tail -n 3 "$log"
}

# 每组只启动一次 go test，按实际通过的顶层结果逐项验收。空匹配、跳过和
# 同名子测试都不能代替必测场景。每个参数是一个完整测试名或带 .* 的名称模式。
run_go() {
  local step="$1" package="$2" mode="$3" pattern names required
  shift 3
  local flags=()
  case "$mode" in
    race) flags=(-race) ;;
    normal) ;;
    *) echo "[s12] invalid Go test mode: $mode" >&2; exit 1 ;;
  esac
  pattern="^($(IFS='|'; echo "$*"))$"
  run_step "$step" go test "${flags[@]}" "$package" -count=1 -v -run "$pattern"
  names="$(awk '/^--- PASS: / { print $3 }' "$LOG_DIR/$step.log")"
  for required in "$@"; do
    if ! grep -Exq "$required" <<<"$names"; then
      echo "[s12] FAILED: $step missing PASS for $required" >&2
      KEEP_LOGS=1
      exit 1
    fi
  done
}

run_go mindfs-acceptance ./server/internal/mindfs normal \
  'TestRunflowProjectionMigration.*' 'TestRunflowCanonicalRead.*' \
  'TestKanbanTestProbeNeverWritesProductionDeviceDB.*' 'TestSetupTestDBTemplateAtSweepsStaleDirsAndCleansUp.*' \
  'TestApprovalReplayNotifiesOnlyCreator.*' 'TestLegacyMigrationDrill.*' \
  'TestRouterJourneyScenario.*' 'TestRouterQuestionJourneyMultiNodeOnlyOneUserQuestion.*' \
  'TestRouterModel429TimeoutAndStreamInterruptDoNotCancelOrRepeatUnknownSideEffects.*' 'TestInterruptKeepsRunningNodeAndContinuesSameSession.*' \
  'TestRouterQueueModeDecisionPersistsMessage.*' 'TestRouterPatchRepairsFailedConditionAndDriverContinues.*' \
  'TestLateCallbackAfterNodeSuccessKeepsCompletion.*' 'TestFinishTaskWorktreeRecoversPathFromRegistryWhenTaskPathChanged.*' \
  'TestWorkflowContinueKeepsOriginalSession.*' 'TestSharedSessionNodesRunSeriallyWithOwnAttribution.*' \
  'TestTaskProjectionKeepsStartedAtEmptyForUnstartedTask.*' 'TestInterruptedRunningTaskReturnsToPendingWithoutCancelling.*' \
  'TestUserTaskPendingAsksExcludesNodeSource.*' 'TestAnsweringRouterCardDoesNotDeliverStraightToNode.*' \
  'TestReconnectRestoresUnhandledPendingAsks.*' 'TestOrphanRunningTaskWithoutSessionAutoVerifiesAndConverges.*' \
  'TestRouterJourneyProactiveScheduledCheck.*' 'TestRouterJourneyProactiveCheckTerminalTaskNeverWakes.*' \
  'TestRouterJourneyScenario'{1..5}'[A-Z].*' \
  TestRouterToolSurfaceMatchesGolden TestRouterToolSurfaceHasNoDirectTools 'TestRouterPrompt.*' 'Test.*RouterAction.*'

# 计划 §20.3：关键并发路径必须在 -race 下通过（CAS 写入、恢复领取、共享写锁）。
run_go mindfs-race ./server/internal/mindfs race \
  TestConcurrentRunflowEditsKeepOneRevisionWinner TestConcurrentRunflowSavesLandOneRevision \
  TestRunflowEditRejectsRevisionLostToAnInterveningSave TestRecoveryConcurrentClaimSingleEffect TestWriterGateCausedByRaceStress

approval_cases=(TestApprovalLostCompletionNeverReplays TestConcurrentApprovalAcrossBrowserRoutes TestApprovalCreationBroadcastsWSAndReadOnlyAlert
  TestTaskPendingAskAnswerApprovalNative TestPlainChatSessionAskAnswerRoundTripUnaffected
  TestSessionBoundAnswerIsHandledThroughSessionPath TestApprovalToolCallerCanDecide
  TestTaskActionCannotDecideUnboundApproval TestApprovalNoLongerRequiresBrowser TestGlobalPendingApproval TestRetiredApprovalRoutes TestRetiredTaskActions
  TestLocalApprovalCancelOwnedOnly TestLocalApprovalListAndDetailAreOwnerScoped TestApprovalWaitWakesOnDecideAndCaps20s)
run_go approval-race ./server/internal/api race "${approval_cases[@]}"
run_go approval-recovery ./server/app normal 'TestWireApprovalLedger.*' \
  TestWireApprovalLedgerInterruptedClaimNeverReplayed TestWireApprovalLedgerCreatesOnlyPendingAsks
run_go cli-surface-tests ./cli/cmd normal TestSurfaceInventoryMatchesGolden

# 计划 §20.3 的全量门禁含 TypeScript 类型检查与 Vitest；worktree 里 web/node_modules
# 常不存在，先给出可执行的提示再失败，不静默跳过。
if [[ ! -d "$ROOT/web/node_modules" ]]; then
  echo "[s12] FAILED: web/node_modules 不存在；先执行 cd web && npm ci 再跑本脚本" >&2
  exit 1
fi
run_step web-gates make test-web
run_step web-build make build-web

isolated_smoke() {
  local root="$LOG_DIR/iso" port
  port="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')"
  if ! MINDFS_ISO_ROOT="$root" MINDFS_ISO_PORT="$port" MINDFS_ISO_KEEP=0 \
    bash scripts/mindfs-iso.sh start; then
    MINDFS_ISO_ROOT="$root" MINDFS_ISO_PORT="$port" bash scripts/mindfs-iso.sh stop >/dev/null 2>&1 || true
    return 1
  fi
  local rc=0
  MINDFS_ISO_ROOT="$root" MINDFS_ISO_PORT="$port" bash scripts/mindfs-iso.sh verify || rc=$?
  MINDFS_ISO_ROOT="$root" MINDFS_ISO_PORT="$port" bash scripts/mindfs-iso.sh stop || return 1
  return "$rc"
}
run_step isolated-instance isolated_smoke

echo "[s12] PASS"