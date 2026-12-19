package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openLegacyMigrationTestDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", taskDBDSN(path))
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func legacyMigrationTestCount(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count query failed: %v\n%s", err, query)
	}
	return n
}

func legacyMigrationTestString(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	var value string
	if err := db.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatalf("scalar query failed: %v\n%s", err, query)
	}
	return value
}

func legacyMigrationTestAudit(
	t *testing.T, db *sql.DB, kind, legacyID string,
) (outcome, newState, targetTable, targetID, legacyState string, detail map[string]any) {
	t.Helper()
	var raw string
	err := db.QueryRow(`
SELECT outcome, new_state, target_table, target_id, legacy_state, detail_json
FROM legacy_migration_map WHERE entity_kind = ? AND legacy_id = ?`, kind, legacyID).
		Scan(&outcome, &newState, &targetTable, &targetID, &legacyState, &raw)
	if err != nil {
		t.Fatalf("audit lookup %s/%s: %v", kind, legacyID, err)
	}
	if err := json.Unmarshal([]byte(raw), &detail); err != nil {
		t.Fatalf("audit detail %s/%s: %v (%s)", kind, legacyID, err, raw)
	}
	return outcome, newState, targetTable, targetID, legacyState, detail
}

func legacyMigrationTestPhase(t *testing.T, report LegacyMigrationDrillReport, name string) LegacyMigrationPhaseReport {
	t.Helper()
	for _, phase := range report.Phases {
		if phase.Name == name {
			return phase
		}
	}
	t.Fatalf("report missing phase %q: %+v", name, report.Phases)
	return LegacyMigrationPhaseReport{}
}

func legacyMigrationTestGapContains(t *testing.T, report LegacyMigrationDrillReport, needle string) {
	t.Helper()
	for _, gap := range report.Gaps {
		if strings.Contains(gap, needle) {
			return
		}
	}
	t.Fatalf("report gaps do not mention %q: %+v", needle, report.Gaps)
}

func legacyMigrationAssertNoTrapWrites(t *testing.T, trapDir string) {
	t.Helper()
	entries, err := os.ReadDir(trapDir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("read trap dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("legacy migration wrote into trap production DB dir %s: %v", trapDir, entries)
	}
}

func TestLegacyMigrationDrillMigratesHistoricalCopy(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	fx := buildLegacyMigrationFixture(t, now)
	workDir := filepath.Join(t.TempDir(), "drill-work")
	trapDir := filepath.Join(t.TempDir(), "production-db-trap")
	t.Setenv("MINDFS_TASK_DB_DIR", trapDir)

	report, err := RunLegacyMigrationDrill(context.Background(), LegacyMigrationDrillOptions{
		HistoricalTaskDBPath:     fx.TaskDBPath,
		HistoricalApprovalDBPath: fx.ApprovalDBPath,
		WorkDir:                  workDir,
		Now:                      now,
	})
	if err != nil {
		t.Fatalf("RunLegacyMigrationDrill: %v", err)
	}
	if !report.SourceUnchanged {
		t.Fatalf("source changed during drill: %+v", report)
	}
	if report.TaskSourceSHA256Before == "" || report.TaskSourceSHA256Before != report.TaskSourceSHA256After {
		t.Fatalf("task source hash mismatch: before=%q after=%q", report.TaskSourceSHA256Before, report.TaskSourceSHA256After)
	}
	if report.ApprovalSourceSHA256Before == "" || report.ApprovalSourceSHA256Before != report.ApprovalSourceSHA256After {
		t.Fatalf("approval source hash mismatch: before=%q after=%q", report.ApprovalSourceSHA256Before, report.ApprovalSourceSHA256After)
	}
	if report.TaskWorkPath != filepath.Join(workDir, "task-kanban.migrated.db") ||
		report.TaskBackupPath != filepath.Join(workDir, "task-kanban.backup.db") ||
		report.ApprovalWorkPath != filepath.Join(workDir, "action-approvals.migrated.db") ||
		report.ApprovalBackupPath != filepath.Join(workDir, "action-approvals.backup.db") {
		t.Fatalf("unexpected drill paths: %+v", report)
	}
	legacyMigrationAssertNoTrapWrites(t, trapDir)

	sourceDB := openLegacyMigrationTestDB(t, fx.TaskDBPath)
	if got := legacyMigrationTestString(t, sourceDB, `SELECT status FROM tasks WHERE id='task-failed'`); got != StatusFail {
		t.Fatalf("source task-failed status changed to %q", got)
	}
	if legacyTableExists(context.Background(), sourceDB, "message_queue") ||
		legacyTableExists(context.Background(), sourceDB, "pending_asks") {
		t.Fatal("source task DB gained migrated tables")
	}
	backupDB := openLegacyMigrationTestDB(t, report.TaskBackupPath)
	if got := legacyMigrationTestString(t, backupDB, `SELECT status FROM tasks WHERE id='task-failed'`); got != StatusFail {
		t.Fatalf("backup task-failed status changed to %q", got)
	}
	if got := legacyMigrationTestString(t, backupDB, `SELECT harness FROM workflow_node_runs WHERE id='nr-legacy-1'`); got != "legacy-harness-value" {
		t.Fatalf("backup lost harness value: %q", got)
	}
	if legacyTableExists(context.Background(), backupDB, "message_queue") {
		t.Fatal("pre-migration backup unexpectedly contains message_queue")
	}

	workDB := openLegacyMigrationTestDB(t, report.TaskWorkPath)
	for _, wantStep := range []string{schemaStepMessageQueue, schemaStepPendingAsks} {
		found := false
		for _, step := range report.SchemaSteps {
			if step == wantStep {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("schema step %q missing from report: %v", wantStep, report.SchemaSteps)
		}
	}
	workflowDDL := legacyMigrationTestString(t, workDB, `SELECT sql FROM sqlite_master WHERE type='table' AND name='workflow_runs'`)
	if strings.Contains(workflowDDL, "task_id TEXT NOT NULL UNIQUE") {
		t.Fatalf("workflow_runs still has legacy UNIQUE(task_id): %s", workflowDDL)
	}
	if legacyTableExists(context.Background(), workDB, "workflow_runs_task_unique_legacy") {
		t.Fatal("legacy workflow_runs rebuild table was not dropped")
	}
	if got := legacyMigrationTestString(t, workDB, `SELECT task_id FROM workflow_runs WHERE id='run-legacy-1'`); got != "task-active" {
		t.Fatalf("workflow run row not preserved: %q", got)
	}
	if hasHarness, err := legacyTableHasColumn(context.Background(), workDB, "workflow_node_runs", "harness"); err != nil || hasHarness {
		t.Fatalf("workflow_node_runs harness column present=%v err=%v", hasHarness, err)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM workflow_node_runs`); got != 12 {
		t.Fatalf("workflow_node_runs count = %d, want 12", got)
	}
	if got := legacyMigrationTestString(t, workDB, `SELECT prev_attempt_id FROM workflow_node_runs WHERE id='nr-legacy-2'`); got != "nr-legacy-1" {
		t.Fatalf("node run attempt history lost: %q", got)
	}
	hasBinding, err := legacyTableHasColumn(context.Background(), workDB, "workflow_node_runs", "binding_version")
	if err != nil || !hasBinding {
		t.Fatalf("workflow_node_runs.binding_version present=%v err=%v", hasBinding, err)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM workflow_node_runs WHERE binding_version = 0`); got != 12 {
		t.Fatalf("binding_version default-zero rows = %d, want 12", got)
	}

	// G01: fail -> cancelled with original failure reason + provenance audit.
	if got := legacyMigrationTestString(t, workDB, `SELECT status FROM tasks WHERE id='task-failed'`); got != StatusCancelled {
		t.Fatalf("task-failed status = %q, want %q", got, StatusCancelled)
	}
	if got := legacyMigrationTestString(t, workDB, `SELECT result_summary FROM tasks WHERE id='task-failed'`); got != "legacy failure: unit tests failed" {
		t.Fatalf("task-failed reason lost: %q", got)
	}
	if report.TaskStatusCounts[StatusCancelled] != 1 || report.TaskStatusCounts[StatusPending] != 4 ||
		report.TaskStatusCounts[StatusRunning] != 1 || report.TaskStatusCounts[StatusSuccess] != 2 {
		t.Fatalf("unexpected task status counts: %+v", report.TaskStatusCounts)
	}
	outcome, newState, _, _, legacyState, detail := legacyMigrationTestAudit(t, workDB, "task", "task-failed")
	if outcome != "migrated" || newState != StatusCancelled || legacyState != StatusFail ||
		detail["failure_reason"] != "legacy failure: unit tests failed" || detail["source"] != "tasks.status" {
		t.Fatalf("task status audit mismatch: outcome=%s new=%s old=%s detail=%+v", outcome, newState, legacyState, detail)
	}
	if phase := legacyMigrationTestPhase(t, report, legacyMigrationPhaseTask); phase.Migrated != 4 ||
		phase.Skipped != 3 || phase.ManualReview != 1 || phase.Rejected != 0 {
		t.Fatalf("task status phase mismatch: %+v", phase)
	}

	// G03: old main_session_key is kept as historical fact, never promoted into router_sessions.
	if got := legacyMigrationTestString(t, workDB, `SELECT main_session_key FROM tasks WHERE id='task-unbound'`); got != "sess-old-unbound-router" {
		t.Fatalf("unbound task main_session_key = %q", got)
	}
	if got := legacyMigrationTestString(t, workDB, `SELECT main_session_key FROM tasks WHERE id='task-active'`); got != "" {
		t.Fatalf("task-active gained main_session_key %q", got)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM router_sessions`); got != 0 {
		t.Fatalf("router_sessions count = %d, want 0 (no implicit rebind)", got)
	}

	// G02: old attempts remain as history while one unique node is projected per graph node.
	if report.MultiAttemptNodeGroups != 3 || report.ProjectedNodeCount != 9 || report.AmbiguousNodeBindings != 1 {
		t.Fatalf("node projection summary mismatch: groups=%d nodes=%d ambiguous=%d",
			report.MultiAttemptNodeGroups, report.ProjectedNodeCount, report.AmbiguousNodeBindings)
	}
	outcome, newState, targetTable, targetID, _, detail := legacyMigrationTestAudit(t, workDB, "runflow_node", "run-legacy-1/build")
	if outcome != "migrated" || newState != "running" || targetTable != "runflow_nodes" ||
		targetID != "legacy-node:run-legacy-1:build" {
		t.Fatalf("node projection audit mismatch: outcome=%s new=%s target=%s/%s", outcome, newState, targetTable, targetID)
	}
	if detail["attempt_count"] != float64(2) || detail["current_session_key"] != "sess-build-2" || detail["binding_state"] != "bound" {
		t.Fatalf("node projection detail mismatch: %+v", detail)
	}
	legacyMigrationTestGapContains(t, report, "G02")

	// G04: only valid pending messages enter message_queue, deduplicated by business key.
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM message_queue`); got != 2 {
		t.Fatalf("message_queue count = %d, want 2", got)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM message_queue WHERE idempotency_key IN (?, ?)`,
		"node:act-legacy-node-msg", "comment:act-legacy-router-msg"); got != 2 {
		t.Fatalf("idempotency keys missing: %d", got)
	}
	type queuedRow struct {
		id, rootID, taskID, runflowID, targetKind, nodeID, sessionKey, body, idem string
		bindingVersion                                                            int64
		createdAt                                                                 string
	}
	queueRows, err := workDB.Query(`
SELECT id, root_id, task_id, runflow_id, target_kind, node_id, target_session_key,
	binding_version, body, idempotency_key, created_at
FROM message_queue ORDER BY id`)
	if err != nil {
		t.Fatalf("query message_queue: %v", err)
	}
	queued := map[string]queuedRow{}
	for queueRows.Next() {
		var row queuedRow
		if err := queueRows.Scan(&row.id, &row.rootID, &row.taskID, &row.runflowID, &row.targetKind,
			&row.nodeID, &row.sessionKey, &row.bindingVersion, &row.body, &row.idem, &row.createdAt); err != nil {
			queueRows.Close()
			t.Fatalf("scan message_queue: %v", err)
		}
		queued[row.id] = row
	}
	if err := queueRows.Err(); err != nil {
		queueRows.Close()
		t.Fatalf("iterate message_queue: %v", err)
	}
	queueRows.Close()
	nodeMsg := queued["legacy-qmsg:task-active:act-legacy-node-msg"]
	if nodeMsg.targetKind != MessageTargetNode || nodeMsg.runflowID != "run-legacy-1" || nodeMsg.nodeID != "build" ||
		nodeMsg.sessionKey != "sess-build-2" || nodeMsg.rootID != "root-a" || nodeMsg.body != "please continue building" ||
		nodeMsg.idem != "node:act-legacy-node-msg" || nodeMsg.bindingVersion != 0 {
		t.Fatalf("node queued message mismatch: %+v", nodeMsg)
	}
	routerMsg := queued["legacy-qmsg:task-active:act-legacy-router-msg"]
	if routerMsg.targetKind != MessageTargetRouter || routerMsg.runflowID != "" || routerMsg.nodeID != "" ||
		routerMsg.sessionKey != "" || routerMsg.body != "router follow-up" || routerMsg.idem != "comment:act-legacy-router-msg" {
		t.Fatalf("router queued message mismatch: %+v", routerMsg)
	}
	for _, row := range queued {
		if parsed, ok := legacyParseTime(row.createdAt); !ok || !parsed.Equal(now) {
			t.Fatalf("queued message created_at = %q, want %s", row.createdAt, now)
		}
	}
	outcome, newState, _, _, _, detail = legacyMigrationTestAudit(t, workDB, "legacy_message", "task-active/act-legacy-node-msg")
	if outcome != "migrated" || newState != "queued" || detail["idempotency_key"] != "node:act-legacy-node-msg" ||
		detail["target_kind"] != MessageTargetNode {
		t.Fatalf("node message audit mismatch: %s %s %+v", outcome, newState, detail)
	}
	outcome, newState, _, _, _, _ = legacyMigrationTestAudit(t, workDB, "legacy_message", "task-active/act-legacy-consumed")
	if outcome != "skipped" || newState != "not_requeued" {
		t.Fatalf("consumed message audit mismatch: %s %s", outcome, newState)
	}
	_, _, _, _, _, detail = legacyMigrationTestAudit(t, workDB, "legacy_message", "task-active/act-legacy-consumed")
	if detail["reason"] != "already_consumed" {
		t.Fatalf("consumed message audit reason = %#v", detail["reason"])
	}
	outcome, newState, _, _, _, detail = legacyMigrationTestAudit(t, workDB, "legacy_message", "task-active/act-legacy-unknown")
	if outcome != "rejected" || newState != "manual_review" || detail["reason"] != "delivery_state_uncertain" {
		t.Fatalf("uncertain message audit mismatch: %s %s %+v", outcome, newState, detail)
	}
	outcome, newState, _, _, _, detail = legacyMigrationTestAudit(t, workDB, "legacy_message", "task-active/act-legacy-orphan-node")
	if outcome != "rejected" || newState != "rejected" || detail["reason"] != "unresolved_node_run_target" {
		t.Fatalf("orphan node message audit mismatch: %s %s %+v", outcome, newState, detail)
	}
	outcome, newState, _, _, _, detail = legacyMigrationTestAudit(t, workDB, "legacy_message", "task-failed/act-legacy-terminal")
	if outcome != "skipped" || newState != "not_requeued" || detail["reason"] != "task_terminal" {
		t.Fatalf("terminal task message audit mismatch: %s %s %+v", outcome, newState, detail)
	}
	if phase := legacyMigrationTestPhase(t, report, legacyMigrationPhaseMessages); phase.Migrated != 2 ||
		phase.Skipped != 2 || phase.Rejected != 2 || phase.ManualReview != 1 {
		t.Fatalf("message phase mismatch: %+v", phase)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM task_activities`); got != 11 {
		t.Fatalf("historical task_activities changed: %d", got)
	}
	if got := legacyMigrationTestString(t, workDB, `SELECT body FROM task_activities WHERE id='act-history-comment'`); got != "historical comment stays historical" {
		t.Fatalf("historical activity body changed: %q", got)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM continue_requests`); got != 6 {
		t.Fatalf("continue_requests count = %d", got)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM outbox_items`); got != 7 {
		t.Fatalf("outbox_items count = %d", got)
	}

	// G05/G06: every pending legacy approval lands as an explicit pending/invalidated/expired ask.
	wantApprovalCounts := LegacyApprovalMigrationCounts{
		Total: 8, Pending: 6, OpenPending: 1, Invalidated: 4, Expired: 1, Unsupported: 2, EndedSkipped: 2, Unlanded: 0,
	}
	if report.ApprovalCounts != wantApprovalCounts {
		t.Fatalf("ApprovalCounts = %+v, want %+v", report.ApprovalCounts, wantApprovalCounts)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM pending_asks`); got != 11 {
		t.Fatalf("pending_asks count = %d, want 11", got)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM pending_asks WHERE status='pending'`); got != 5 {
		t.Fatalf("open pending_asks = %d, want 5", got)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM pending_asks WHERE status='invalidated'`); got != 5 {
		t.Fatalf("invalidated pending_asks = %d, want 5", got)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM pending_asks WHERE status='expired'`); got != 1 {
		t.Fatalf("expired pending_asks = %d, want 1", got)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM pending_asks WHERE status IN ('approved','executing','execution_unknown','executed','rejected','failed','delivered')`); got != 0 {
		t.Fatalf("migration auto-executed or approved %d asks", got)
	}
	approvalBackupDB := openLegacyMigrationTestDB(t, report.ApprovalBackupPath)
	if got := legacyMigrationTestCount(t, approvalBackupDB, `SELECT COUNT(*) FROM action_approvals`); got != 8 {
		t.Fatalf("approval backup count = %d, want 8", got)
	}
	approvalWorkDB := openLegacyMigrationTestDB(t, report.ApprovalWorkPath)
	if got := legacyMigrationTestCount(t, approvalWorkDB, `SELECT COUNT(*) FROM action_approvals`); got != 8 {
		t.Fatalf("approval work copy count = %d, want 8", got)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM legacy_migration_map WHERE entity_kind='action_approval'`); got != 8 {
		t.Fatalf("action approval audit rows = %d, want 8", got)
	}
	for _, skippedID := range []string{"apr-executed", "apr-rejected"} {
		outcome, newState, targetTable, targetID, _, detail := legacyMigrationTestAudit(t, workDB, "action_approval", skippedID)
		if outcome != "skipped" || newState != "not_migrated" || targetTable != "pending_asks" ||
			targetID != "" || detail["reason"] != "legacy_approval_not_pending" {
			t.Fatalf("ended approval %s audit mismatch: %s %s %s %s %+v", skippedID, outcome, newState, targetTable, targetID, detail)
		}
	}
	for _, rejectedID := range []string{"apr-task-terminate", "apr-git-merge"} {
		outcome, newState, _, targetID, _, detail := legacyMigrationTestAudit(t, workDB, "action_approval", rejectedID)
		if outcome != "rejected" || newState != "invalidated" || targetID != rejectedID ||
			detail["unsupported"] != true || detail["reason"] != "unsupported_action_kind" {
			t.Fatalf("unsupported approval %s audit mismatch: %s %s %s %+v", rejectedID, outcome, newState, targetID, detail)
		}
	}
	askStore := NewPendingAskStore(workDB)
	openAsk, err := askStore.GetPendingAsk(context.Background(), "apr-session-delete")
	if err != nil {
		t.Fatalf("get migrated open ask: %v", err)
	}
	if openAsk.Status != PendingAskStatusPending || openAsk.Source != PendingAskSourceActionGate ||
		openAsk.Kind != PendingAskKindApproval || openAsk.TaskID != "task-active" ||
		openAsk.SessionKey != "sess-old" || openAsk.RootID != "root-a" || openAsk.OriginNode != "pc-wsl" ||
		openAsk.ActionKind != "session.delete" || openAsk.DecisionID != "legacy-action-approval:apr-session-delete" ||
		openAsk.ActionSummary != "legacy summary" || openAsk.ActionReason != "legacy approval reason" ||
		openAsk.UserID != "user-1" || openAsk.CallerRole != "router" || openAsk.CallerAgent != "claude" ||
		openAsk.ActionTarget["task_id"] != "task-active" || openAsk.ActionTarget["node_id"] != "pc-wsl" ||
		openAsk.ActionTarget["root_id"] != "root-a" || openAsk.ActionTarget["session_key"] != "sess-old" ||
		openAsk.ActionPayload["session_key"] != "sess-old" || len(openAsk.ActionPrecondition) != 0 ||
		openAsk.ExpiresAt == nil || !openAsk.ExpiresAt.Equal(now.Add(24*time.Hour)) ||
		!openAsk.CreatedAt.Equal(now.Add(-time.Hour)) {
		t.Fatalf("open migrated ask mismatch: %+v", openAsk)
	}
	for id, wantReason := range map[string]string{
		"apr-task-terminate":   "unsupported_action_kind",
		"apr-git-merge":        "unsupported_action_kind",
		"apr-expired":          "legacy_approval_expired",
		"apr-bad-payload":      "invalid_action_payload",
		"apr-bad-precondition": "invalid_action_precondition",
	} {
		ask, err := askStore.GetPendingAsk(context.Background(), id)
		if err != nil {
			t.Fatalf("get invalidated/expired ask %s: %v", id, err)
		}
		wantStatus := PendingAskStatusInvalidated
		if id == "apr-expired" {
			wantStatus = PendingAskStatusExpired
		}
		if ask.Status != wantStatus || ask.EndReason != wantReason || ask.EndedBy != PendingAskActorController {
			t.Fatalf("ask %s status/end mismatch: %+v", id, ask)
		}
	}
	for _, endedID := range []string{"apr-executed", "apr-rejected"} {
		if _, err := askStore.GetPendingAsk(context.Background(), endedID); !errors.Is(err, ErrPendingAskNotFound) {
			t.Fatalf("ended approval %s should not migrate, err=%v", endedID, err)
		}
	}
	if phase := legacyMigrationTestPhase(t, report, legacyMigrationPhaseApprovals); phase.Migrated != 1 ||
		phase.Skipped != 2 || phase.Rejected != 5 || phase.ManualReview != 0 {
		t.Fatalf("approval phase mismatch: %+v", phase)
	}

	if report.BeforeCounts["message_queue"] != 0 || report.BeforeCounts["pending_asks"] != 0 ||
		report.BeforeCounts["tasks"] != 8 || report.BeforeCounts["workflow_node_runs"] != 12 {
		t.Fatalf("BeforeCounts mismatch: %+v", report.BeforeCounts)
	}
	if report.AfterCounts["message_queue"] != 2 || report.AfterCounts["pending_asks"] != 11 ||
		report.AfterCounts["tasks"] != 8 || report.AfterCounts["workflow_node_runs"] != 12 ||
		report.AfterCounts["runflow_nodes"] != 9 || report.AfterCounts["task_activities"] != 11 ||
		report.AfterCounts["legacy_migration_map"] != 39 {
		t.Fatalf("AfterCounts mismatch: %+v", report.AfterCounts)
	}
	legacyMigrationTestGapContains(t, report, "G02")
	legacyMigrationTestGapContains(t, report, "G04")
	legacyMigrationTestGapContains(t, report, "G06")
	legacyMigrationTestGapContains(t, report, "未决提问")
	legacyMigrationTestGapContains(t, report, "未接入")
	legacyMigrationAssertNoTrapWrites(t, trapDir)
}
