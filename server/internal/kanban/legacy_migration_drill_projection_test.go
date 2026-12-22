package kanban

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLegacyMigrationDrillProjectsUniqueNodesMapsStatusesAndQuestions(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	fx := buildLegacyMigrationFixture(t, now)
	source := openLegacyMigrationTestDB(t, fx.TaskDBPath)
	if _, err := source.Exec(`INSERT INTO tasks (id, task_number, root_id, task_template_id, task_template_name,
		template_snapshot_json, current_stage_index, status, scheduler_admitted, main_session_key,
		result_summary, aux_session_error, created_at, updated_at, name, task_stages_json)
		VALUES ('never-started', 9, 'root-a', '', '', '{}', 0, 'pending', 0, '', '', '', ?, ?, 'new', '[]')`,
		now.Format(time.RFC3339), now.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(t.TempDir(), "drill-work")
	report, err := RunLegacyMigrationDrill(context.Background(), LegacyMigrationDrillOptions{
		HistoricalTaskDBPath:     fx.TaskDBPath,
		HistoricalApprovalDBPath: fx.ApprovalDBPath,
		WorkDir:                  workDir,
		Now:                      now,
	})
	if err != nil {
		t.Fatalf("RunLegacyMigrationDrill: %v", err)
	}
	if report.ProjectedNodeCount != 9 || report.MultiAttemptNodeGroups != 3 || report.AmbiguousNodeBindings != 1 {
		t.Fatalf("projection summary: nodes=%d groups=%d ambiguous=%d",
			report.ProjectedNodeCount, report.MultiAttemptNodeGroups, report.AmbiguousNodeBindings)
	}
	if len(report.NodeDiagnostics) != 2 {
		t.Fatalf("node diagnostics = %v, want 2 (verify ambiguity + unknown inspect)", report.NodeDiagnostics)
	}
	nodePhase := legacyMigrationTestPhase(t, report, legacyMigrationPhaseNodes)
	if nodePhase.Migrated != 7 || nodePhase.ManualReview != 2 || nodePhase.Skipped != 0 || nodePhase.Rejected != 0 {
		t.Fatalf("node phase mismatch: %+v", nodePhase)
	}

	workDB := openLegacyMigrationTestDB(t, report.TaskWorkPath)
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM runflow_nodes`); got != 9 {
		t.Fatalf("runflow_nodes = %d, want 9", got)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM (SELECT runflow_id, graph_node_id FROM runflow_nodes GROUP BY runflow_id, graph_node_id HAVING COUNT(*) > 1)`); got != 0 {
		t.Fatalf("duplicate runflow_nodes keys = %d", got)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM workflow_node_runs`); got != 12 {
		t.Fatalf("legacy attempt rows must stay as history: %d", got)
	}

	type nodeRow struct {
		id, taskID, runflowID, graphNodeID, name, kind, agent, model string
		status, pendingReason, currentSession, bindingState          string
		bindingVersion, everBound, attemptCount                      int
		outputJSON, sessionHistoryJSON, attemptHistoryJSON           string
		diagnostic                                                   string
	}
	readNode := func(runID, nodeID string) nodeRow {
		t.Helper()
		var row nodeRow
		err := workDB.QueryRow(`
SELECT id, task_id, runflow_id, graph_node_id, name, kind, agent, model, status,
	pending_reason, current_session_key, binding_state, binding_version, ever_bound,
	attempt_count, output_json, session_history_json, attempt_history_json, diagnostic
FROM runflow_nodes WHERE runflow_id = ? AND graph_node_id = ?`, runID, nodeID).Scan(
			&row.id, &row.taskID, &row.runflowID, &row.graphNodeID, &row.name, &row.kind,
			&row.agent, &row.model, &row.status, &row.pendingReason, &row.currentSession,
			&row.bindingState, &row.bindingVersion, &row.everBound, &row.attemptCount,
			&row.outputJSON, &row.sessionHistoryJSON, &row.attemptHistoryJSON, &row.diagnostic)
		if err != nil {
			t.Fatalf("read runflow node %s/%s: %v", runID, nodeID, err)
		}
		return row
	}
	build := readNode("run-legacy-1", "build")
	if build.id != "legacy-node:run-legacy-1:build" || build.taskID != "task-active" ||
		build.name != "Build" || build.kind != "task" || build.agent != "claude" || build.model != "sonnet" ||
		build.status != "running" || build.pendingReason != "" || build.currentSession != "sess-build-2" ||
		build.bindingState != "bound" || build.bindingVersion != 0 || build.everBound != 1 ||
		build.attemptCount != 2 || build.outputJSON != `{}` {
		t.Fatalf("build projection mismatch: %+v", build)
	}
	var buildHistory []map[string]any
	if err := json.Unmarshal([]byte(build.attemptHistoryJSON), &buildHistory); err != nil || len(buildHistory) != 2 {
		t.Fatalf("build attempt history: %v %s", err, build.attemptHistoryJSON)
	}
	if buildHistory[0]["attempt_id"] != "nr-legacy-1" || buildHistory[0]["legacy_status"] != "failed" ||
		buildHistory[0]["mapped_status"] != "fail" || buildHistory[0]["session_key"] != "sess-build-1" ||
		buildHistory[1]["attempt_id"] != "nr-legacy-2" || buildHistory[1]["mapped_status"] != "running" ||
		buildHistory[1]["session_key"] != "sess-build-2" || buildHistory[1]["prev_attempt_id"] != "nr-legacy-1" {
		t.Fatalf("build attempt history content: %+v", buildHistory)
	}
	if build.sessionHistoryJSON != `["sess-build-1"]` {
		t.Fatalf("build session history = %s", build.sessionHistoryJSON)
	}

	deploy := readNode("run-legacy-1", "deploy")
	if deploy.bindingState != "unbound" || deploy.everBound != 1 || deploy.currentSession != "" ||
		deploy.status != "pending" || deploy.pendingReason != "legacy_queued" || deploy.attemptCount != 2 ||
		!strings.Contains(deploy.outputJSON, "deploy-evidence") ||
		!strings.Contains(deploy.sessionHistoryJSON, "sess-deploy-old") {
		t.Fatalf("deploy explicit unbind projection mismatch: %+v", deploy)
	}
	verify := readNode("run-legacy-1", "verify")
	if verify.bindingState != "ambiguous" || verify.currentSession != "" ||
		verify.status != "pending" || verify.pendingReason != "ambiguous_session_binding" ||
		!strings.Contains(verify.diagnostic, "disagree on session binding") ||
		!strings.Contains(verify.sessionHistoryJSON, "sess-verify-a") ||
		!strings.Contains(verify.sessionHistoryJSON, "sess-verify-b") {
		t.Fatalf("verify ambiguous projection mismatch: %+v", verify)
	}
	notify := readNode("run-legacy-1", "notify")
	auditNode := readNode("run-legacy-1", "audit")
	inspect := readNode("run-legacy-1", "inspect")
	if notify.status != "pending" || notify.pendingReason != "legacy_queued" || notify.currentSession != "sess-notify-1" {
		t.Fatalf("notify projection mismatch: %+v", notify)
	}
	if auditNode.status != "pending" || auditNode.pendingReason != "legacy_waiting_user" {
		t.Fatalf("audit waiting_user projection mismatch: %+v", auditNode)
	}
	if inspect.status != "pending" || inspect.pendingReason != "legacy_unknown_requires_evidence" ||
		inspect.diagnostic == "" || inspect.currentSession != "sess-inspect-1" {
		t.Fatalf("inspect unknown projection mismatch: %+v", inspect)
	}
	if gap := readNode("run-success-gap", "gap"); gap.taskID != "task-success-gap" ||
		gap.status != "pending" || gap.pendingReason != "legacy_waiting_user" {
		t.Fatalf("gap node projection mismatch: %+v", gap)
	}
	if done := readNode("run-success-ok", "done"); done.status != "success" || done.name != "Done" {
		t.Fatalf("done node projection mismatch: %+v", done)
	}
	outcome, newState, targetTable, targetID, legacyState, detail := legacyMigrationTestAudit(t, workDB, "runflow_node", "run-legacy-1/verify")
	if outcome != "manual_review" || newState != "pending" || targetTable != "runflow_nodes" ||
		targetID != "legacy-node:run-legacy-1:verify" || legacyState != "running" ||
		detail["binding_state"] != "ambiguous" || detail["attempt_count"] != float64(2) {
		t.Fatalf("verify audit mismatch: %s %s %s/%s legacy=%s detail=%+v", outcome, newState, targetTable, targetID, legacyState, detail)
	}

	// Task status mapping per plan 16.2, including last_error compatibility columns.
	if has, err := legacyTableHasColumn(context.Background(), workDB, "tasks", "started_at"); err != nil || !has {
		t.Fatalf("tasks.started_at missing: has=%v err=%v", has, err)
	}
	if has, err := legacyTableHasColumn(context.Background(), workDB, "tasks", "last_error"); err != nil || !has {
		t.Fatalf("tasks.last_error missing: has=%v err=%v", has, err)
	}
	wantTaskStatus := map[string]string{
		"task-active": StatusRunning, "task-unbound": StatusPending, "task-failed": StatusCancelled,
		"task-paused": StatusPending, "task-waiting": StatusPending, "task-running-stale": StatusPending,
		"task-success": StatusSuccess, "task-success-gap": StatusSuccess,
	}
	for id, want := range wantTaskStatus {
		if got := legacyMigrationTestString(t, workDB, `SELECT started_at FROM tasks WHERE id = ?`, id); got == "" {
			t.Errorf("previously started task %s lost start evidence", id)
		}
		if got := legacyMigrationTestString(t, workDB, `SELECT status FROM tasks WHERE id = ?`, id); got != want {
			t.Fatalf("task %s status = %q, want %q", id, got, want)
		}
	}
	if got := legacyMigrationTestString(t, workDB, `SELECT main_session_key FROM tasks WHERE id = 'task-unbound'`); got != "sess-old-unbound-router" {
		t.Fatalf("unbound main_session_key lost: %q", got)
	}
	if got := legacyMigrationTestString(t, workDB, `SELECT last_error FROM tasks WHERE id = 'task-failed'`); got != "legacy transport failure" {
		t.Fatalf("task-failed last_error = %q", got)
	}
	if got := legacyMigrationTestString(t, workDB, `SELECT result_summary FROM tasks WHERE id = 'task-failed'`); got != "legacy failure: unit tests failed" {
		t.Fatalf("task-failed result_summary = %q", got)
	}
	taskPhase := legacyMigrationTestPhase(t, report, legacyMigrationPhaseTask)
	if got := legacyMigrationTestString(t, workDB, `SELECT started_at FROM tasks WHERE id='never-started'`); got != "" {
		t.Fatalf("unstarted task gained started_at=%q", got)
	}
	if taskPhase.Migrated != 4 || taskPhase.Skipped != 4 || taskPhase.ManualReview != 1 || taskPhase.Rejected != 0 {
		t.Fatalf("task phase mismatch: %+v", taskPhase)
	}
	outcome, newState, _, _, _, detail = legacyMigrationTestAudit(t, workDB, "task", "task-running-stale")
	if outcome != "migrated" || newState != "pending" || detail["pending_reason"] != "running_without_active_node_runs" ||
		detail["active_node_count"] != float64(0) {
		t.Fatalf("running-stale audit mismatch: %s %s %+v", outcome, newState, detail)
	}
	outcome, newState, _, _, _, detail = legacyMigrationTestAudit(t, workDB, "task", "task-success-gap")
	if outcome != "manual_review" || newState != "success" || detail["non_terminal_node_count"] != float64(1) {
		t.Fatalf("success-gap audit mismatch: %s %s %+v", outcome, newState, detail)
	}
	outcome, newState, _, _, _, detail = legacyMigrationTestAudit(t, workDB, "task", "task-failed")
	if outcome != "migrated" || newState != "cancelled" ||
		detail["failure_reason"] != "legacy failure: unit tests failed" ||
		detail["last_error"] != "legacy transport failure" {
		// G-WTQ 后 aux_session_error 的折叠发生在 MigrateTaskSchema（退役迁移），
		// 演练读到的 last_error 已是折叠值，不再有 aux_session_error 这个 source 标记。
		t.Fatalf("failed task audit mismatch: %s %s %+v", outcome, newState, detail)
	}
	outcome, newState, _, _, _, detail = legacyMigrationTestAudit(t, workDB, "task", "task-paused")
	if outcome != "migrated" || newState != "pending" || detail["pending_reason"] != "legacy_paused" {
		t.Fatalf("paused task audit mismatch: %s %s %+v", outcome, newState, detail)
	}
	outcome, _, _, _, _, detail = legacyMigrationTestAudit(t, workDB, "task", "task-waiting")
	if outcome != "migrated" || detail["pending_reason"] != "legacy_waiting_user" {
		t.Fatalf("waiting task audit mismatch: %s %+v", outcome, detail)
	}

	// Non-approval pending questions migrate to unified pending_asks.
	if report.QuestionCounts.Total != 8 || report.QuestionCounts.Waiting != 7 ||
		report.QuestionCounts.Migrated != 5 || report.QuestionCounts.Open != 4 ||
		report.QuestionCounts.Invalidated != 1 || report.QuestionCounts.Skipped != 2 ||
		report.QuestionCounts.Rejected != 1 {
		t.Fatalf("question counts mismatch: %+v", report.QuestionCounts)
	}
	qPhase := legacyMigrationTestPhase(t, report, legacyMigrationPhaseQuestions)
	if qPhase.Migrated != 5 || qPhase.Skipped != 2 || qPhase.Rejected != 1 || qPhase.ManualReview != 1 {
		t.Fatalf("question phase mismatch: %+v", qPhase)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM pending_asks WHERE kind = 'question'`); got != 5 {
		t.Fatalf("question pending_asks = %d, want 5", got)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM pending_asks WHERE kind = 'question' AND status = 'pending'`); got != 4 {
		t.Fatalf("open question pending_asks = %d, want 4", got)
	}
	store := NewPendingAskStore(workDB)
	ctx := context.Background()
	nodeAsk, err := store.GetPendingAsk(ctx, "legacy-question:task-active:q-node")
	if err != nil {
		t.Fatalf("get q-node ask: %v", err)
	}
	if nodeAsk.Source != PendingAskSourceNode || nodeAsk.Kind != PendingAskKindQuestion ||
		nodeAsk.TaskID != "task-active" || nodeAsk.RunflowID != "run-legacy-1" || nodeAsk.NodeID != "build" ||
		nodeAsk.SessionKey != "sess-build-2" || nodeAsk.ToolCallID != "tool-q-node" ||
		nodeAsk.Status != PendingAskStatusPending || nodeAsk.DecisionID != "legacy-question:task-active:q-node" {
		t.Fatalf("node question ask mismatch: %+v", nodeAsk)
	}
	if len(nodeAsk.Questions) != 1 || nodeAsk.Questions[0].ID != "deploy_target" ||
		nodeAsk.Questions[0].Question != "Choose target" || nodeAsk.Questions[0].Header != "Deploy" ||
		nodeAsk.Questions[0].AllowFreeText || nodeAsk.Questions[0].MultiSelect ||
		len(nodeAsk.Questions[0].Options) != 2 ||
		nodeAsk.Questions[0].Options[0].ID != "deploy_target_o_0" ||
		nodeAsk.Questions[0].Options[0].Label != "staging" ||
		nodeAsk.Questions[0].Options[1].ID != "prod" ||
		nodeAsk.Questions[0].Options[1].Label != "production" {
		t.Fatalf("node question payload mismatch: %+v", nodeAsk.Questions)
	}
	if got := nodeAsk.CreatedAt.UTC().Format(time.RFC3339Nano); got != now.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("question created_at = %s", got)
	}
	sessionAsk, err := store.GetPendingAsk(ctx, "legacy-question:task-unbound:q-session")
	if err != nil || sessionAsk.Source != PendingAskSourceSession || sessionAsk.SessionKey != "sess-old-unbound-router" ||
		len(sessionAsk.Questions) != 1 || len(sessionAsk.Questions[0].Options) != 2 ||
		sessionAsk.Questions[0].Options[0].ID != "q_0_o_0" || sessionAsk.Questions[0].Options[1].ID != "q_0_o_1" {
		t.Fatalf("session question ask mismatch: %+v err=%v", sessionAsk, err)
	}
	routerAsk, err := store.GetPendingAsk(ctx, "legacy-question:task-paused:q-router")
	if err != nil || routerAsk.Source != PendingAskSourceRouter || routerAsk.TaskID != "task-paused" ||
		len(routerAsk.Questions) != 1 || routerAsk.Questions[0].Question != "Proceed?" ||
		len(routerAsk.Questions[0].Options) != 2 || routerAsk.Questions[0].AllowFreeText {
		t.Fatalf("router question ask mismatch: %+v err=%v", routerAsk, err)
	}
	bodyAsk, err := store.GetPendingAsk(ctx, "legacy-question:task-waiting:q-body")
	if err != nil || bodyAsk.Source != PendingAskSourceRouter || len(bodyAsk.Questions) != 1 ||
		bodyAsk.Questions[0].ID != "q_0" || bodyAsk.Questions[0].Question != "Approve legacy body question?" ||
		!bodyAsk.Questions[0].AllowFreeText || len(bodyAsk.Questions[0].Options) != 0 {
		t.Fatalf("body question ask mismatch: %+v err=%v", bodyAsk, err)
	}
	terminalAsk, err := store.GetPendingAsk(ctx, "legacy-question:task-success:q-missing-node")
	if err != nil || terminalAsk.Source != PendingAskSourceSession || terminalAsk.SessionKey != "sess-fallback" ||
		terminalAsk.Status != PendingAskStatusInvalidated || terminalAsk.EndReason != "legacy_task_terminal" {
		t.Fatalf("terminal fallback question mismatch: %+v err=%v", terminalAsk, err)
	}

	for _, tc := range []struct {
		legacyID, outcome, newState, reason string
	}{
		{"task-active/q-answered", "skipped", "skipped", "legacy_question_not_waiting"},
		{"task-active/q-stale-answered", "skipped", "skipped", "already_answered"},
		{"task-active/q-invalid", "rejected", "rejected", "invalid_question_payload"},
	} {
		outcome, newState, _, _, _, detail := legacyMigrationTestAudit(t, workDB, "legacy_question", tc.legacyID)
		if outcome != tc.outcome || newState != tc.newState || detail["reason"] != tc.reason {
			t.Fatalf("question audit %s mismatch: %s %s %+v", tc.legacyID, outcome, newState, detail)
		}
	}
	outcome, newState, targetTable, targetID, _, detail = legacyMigrationTestAudit(t, workDB, "legacy_question", "task-success/q-missing-node")
	if outcome != "migrated" || newState != string(PendingAskStatusInvalidated) || targetTable != "pending_asks" ||
		targetID != "legacy-question:task-success:q-missing-node" || detail["source"] != string(PendingAskSourceSession) {
		t.Fatalf("fallback question audit mismatch: %s %s %s/%s %+v", outcome, newState, targetTable, targetID, detail)
	}
	legacyMigrationTestGapContains(t, report, "旧未决提问已拒绝")
	legacyMigrationTestGapContains(t, report, "旧未决提问来源回退")
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM message_queue`); got != 2 {
		t.Fatalf("status/question migration must not enqueue messages: %d", got)
	}
}
