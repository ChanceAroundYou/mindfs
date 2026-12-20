#!/usr/bin/env bash
# Router 生命周期 S0–S12 关键验收集合（迁移演练、旅程场景、权威/并发/故障回放、工具与 CLI 面）。
# 全量 go test ./... 仍由收尾门禁执行；本脚本提供可复跑的定点验收证据。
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

ACCEPTANCE_REGEX='^(TestLegacyMigrationDrill|TestRouterJourneyScenario|TestInterruptKeepsRunningNodeAndContinuesSameSession|TestRouterQueueModeDecisionPersistsMessage|TestRouterPatchRepairsFailedConditionAndDriverContinues|TestLateCallbackAfterNodeSuccessKeepsCompletion|TestFinishTaskWorktreeRecoversPathFromRegistryWhenTaskPathChanged|TestWorkflowContinueKeepsOriginalSession|TestSharedSessionNodesRunSeriallyWithOwnAttribution|TestTaskProjectionKeepsStartedAtEmptyForUnstartedTask|TestInterruptedRunningTaskReturnsToPendingWithoutCancelling|TestUserTaskPendingAsksExcludesNodeSource|TestAnsweringRouterCardDoesNotDeliverStraightToNode|TestReconnectRestoresUnhandledPendingAsks|TestOrphanRunningTaskWithoutSessionAutoVerifiesAndConverges)'
run_step kanban-acceptance go test ./server/internal/kanban -count=1 -run "$ACCEPTANCE_REGEX"

run_step router-surface-tests go test ./server/internal/kanban -count=1 -run '^(TestRouterToolSurfaceMatchesGolden|TestRouterToolSurfaceHasNoDirectTools|TestRouterPrompt.*|TestRouterAction.*)$'
run_step cli-surface-tests go test ./cli/cmd -count=1 -run '^TestSurfaceInventoryMatchesGolden$'

echo "[s12] PASS"