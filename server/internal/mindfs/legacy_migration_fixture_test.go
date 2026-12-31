package mindfs

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type legacyDrillFixture struct {
	TaskDBPath     string
	ApprovalDBPath string
}

const legacyDrillTasksDDL = `
CREATE TABLE tasks (
	id TEXT PRIMARY KEY,
	task_number INTEGER NOT NULL DEFAULT 0,
	root_id TEXT NOT NULL,
	task_template_id TEXT NOT NULL,
	task_template_name TEXT NOT NULL,
	template_snapshot_json TEXT NOT NULL,
	current_stage_index INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'pending',
	scheduler_admitted INTEGER NOT NULL DEFAULT 0,
	main_session_key TEXT NOT NULL DEFAULT '',
	result_summary TEXT NOT NULL DEFAULT '',
	worktree_root_id TEXT NOT NULL DEFAULT '',
	worktree_path TEXT NOT NULL DEFAULT '',
	aux_ask_user_waiting INTEGER NOT NULL DEFAULT 0,
	aux_has_plan INTEGER NOT NULL DEFAULT 0,
	aux_has_todos INTEGER NOT NULL DEFAULT 0,
	aux_has_task INTEGER NOT NULL DEFAULT 0,
	aux_session_error TEXT NOT NULL DEFAULT '',
	labels_json TEXT NOT NULL DEFAULT '[]',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	completed_at TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL DEFAULT '',
	task_stages_json TEXT NOT NULL DEFAULT '[]'
);`

const legacyDrillActivitiesDDL = `
CREATE TABLE task_activities (
	id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	type TEXT NOT NULL DEFAULT 'user_comment',
	author TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL DEFAULT '',
	workflow_choice TEXT NOT NULL DEFAULT 'empty',
	workflow_version_id TEXT NOT NULL DEFAULT '',
	run_id TEXT NOT NULL DEFAULT '',
	node_run_id TEXT NOT NULL DEFAULT '',
	root_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL DEFAULT '{}',
	session_key TEXT NOT NULL DEFAULT '',
	tool_use_id TEXT NOT NULL DEFAULT '',
	completed_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (task_id, id)
);`

const legacyDrillOutboxDDL = `
CREATE TABLE continue_requests (
	request_id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	comment_id TEXT NOT NULL,
	root_id TEXT NOT NULL DEFAULT '',
	node_run_id TEXT NOT NULL DEFAULT '',
	session_key TEXT NOT NULL DEFAULT '',
	message TEXT NOT NULL DEFAULT '',
	author TEXT NOT NULL DEFAULT '',
	workflow_choice TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'queued',
	prev_attempt_id TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	UNIQUE(task_id, comment_id)
);
CREATE TABLE outbox_items (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL,
	request_id TEXT NOT NULL,
	node_run_id TEXT NOT NULL DEFAULT '',
	session_key TEXT NOT NULL DEFAULT '',
	message TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'recorded',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);`

const legacyDrillWorkflowDDL = `
CREATE TABLE workflow_runs (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL UNIQUE,
	version TEXT NOT NULL DEFAULT '',
	revision INTEGER NOT NULL DEFAULT 1,
	graph_json TEXT NOT NULL,
	node_states_json TEXT NOT NULL DEFAULT '{}',
	node_outputs_json TEXT NOT NULL DEFAULT '{}',
	selected_routes_json TEXT NOT NULL DEFAULT '{}',
	loop_state_json TEXT NOT NULL DEFAULT '{}',
	loop_exit_expr_json TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE workflow_node_runs (
	id TEXT PRIMARY KEY,
	run_id TEXT NOT NULL,
	node_id TEXT NOT NULL,
	loop_path TEXT NOT NULL DEFAULT '',
	iteration INTEGER NOT NULL DEFAULT 0,
	attempt INTEGER NOT NULL DEFAULT 1,
	agent TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	session_key TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	input_json TEXT NOT NULL DEFAULT '{}',
	output_json TEXT NOT NULL DEFAULT '{}',
	started_at TEXT NOT NULL DEFAULT '',
	finished_at TEXT NOT NULL DEFAULT '',
	prev_attempt_id TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	harness TEXT NOT NULL DEFAULT '',
	UNIQUE(run_id, node_id, loop_path, iteration, attempt)
);`

const legacyDrillApprovalsDDL = `
CREATE TABLE action_approvals (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL DEFAULT '',
	origin_node TEXT NOT NULL DEFAULT '',
	origin_root_id TEXT NOT NULL DEFAULT '',
	origin_session TEXT NOT NULL DEFAULT '',
	origin_task_id TEXT NOT NULL DEFAULT '',
	caller_role TEXT NOT NULL DEFAULT '',
	caller_agent TEXT NOT NULL DEFAULT '',
	reason TEXT NOT NULL DEFAULT '',
	target_node TEXT NOT NULL DEFAULT '',
	target_root_id TEXT NOT NULL DEFAULT '',
	action_kind TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL DEFAULT '{}',
	precondition_json TEXT NOT NULL DEFAULT '{}',
	status TEXT NOT NULL DEFAULT 'pending',
	decision_note TEXT NOT NULL DEFAULT '',
	decided_by TEXT NOT NULL DEFAULT '',
	decided_at TEXT NOT NULL DEFAULT '',
	execution_status INTEGER NOT NULL DEFAULT 0,
	execution_error TEXT NOT NULL DEFAULT '',
	executed_at TEXT NOT NULL DEFAULT '',
	expires_at TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);`

func buildLegacyMigrationFixture(t *testing.T, now time.Time) legacyDrillFixture {
	t.Helper()
	root := t.TempDir()
	taskPath := filepath.Join(root, "source", "mindfs-tasks.db")
	approvalPath := filepath.Join(root, "source", "action-approvals.db")
	if err := os.MkdirAll(filepath.Dir(taskPath), 0o755); err != nil {
		t.Fatalf("create fixture source dir: %v", err)
	}
	legacyMustOpen := func(path string) *sql.DB {
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatalf("open fixture %s: %v", path, err)
		}
		return db
	}
	execAll := func(db *sql.Tx, statements ...string) {
		for _, stmt := range statements {
			if _, err := db.Exec(stmt); err != nil {
				t.Fatalf("fixture DDL: %v\n%s", err, stmt)
			}
		}
	}
	execArgs := func(db *sql.Tx, query string, args ...any) {
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatalf("fixture insert: %v\n%s", err, query)
		}
	}
	ts := now.UTC().Format(time.RFC3339Nano)
	past := now.Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	future := now.Add(24 * time.Hour).UTC().Format(time.RFC3339Nano)

	taskDB := legacyMustOpen(taskPath)
	taskTx, err := taskDB.Begin()
	if err != nil {
		t.Fatalf("begin fixture task transaction: %v", err)
	}
	defer taskTx.Rollback()
	execAll(taskTx, legacyDrillTasksDDL, legacyDrillActivitiesDDL, legacyDrillOutboxDDL, legacyDrillWorkflowDDL)
	for _, task := range []struct {
		id, rootID, status, resultSummary, mainSession, auxError string
		number                                                   int
	}{
		{"task-active", "root-a", StatusRunning, "", "", "", 1},
		{"task-unbound", "root-a", StatusPending, "", "sess-old-unbound-router", "", 2},
		{"task-failed", "root-a", "fail", "legacy failure: unit tests failed", "", "legacy transport failure", 3},
		{"task-paused", "root-a", "paused", "", "", "", 4},
		{"task-waiting", "root-a", "waiting_user", "", "", "", 5},
		{"task-running-stale", "root-a", StatusRunning, "", "", "", 6},
		{"task-success", "root-a", StatusSuccess, "", "", "", 7},
		{"task-success-gap", "root-a", StatusSuccess, "", "", "", 8},
	} {
		execArgs(taskTx, `
INSERT INTO tasks (id, task_number, root_id, task_template_id, task_template_name,
	template_snapshot_json, current_stage_index, status, scheduler_admitted,
	main_session_key, result_summary, aux_session_error, created_at, updated_at, name, task_stages_json)
VALUES (?, ?, ?, '', '', '{}', 0, ?, 1, ?, ?, ?, ?, ?, ?, '[]')`,
			task.id, task.number, task.rootID, task.status, task.mainSession, task.resultSummary,
			task.auxError, ts, ts, task.id)
	}
	legacyGraph := `{"nodes":[{"id":"build","name":"Build","kind":"task"},{"id":"review","name":"Review","kind":"review"},{"id":"deploy","name":"Deploy","kind":"task"},{"id":"verify","name":"Verify","kind":"verify"},{"id":"notify","name":"Notify","kind":"notify"},{"id":"audit","name":"Audit","kind":"audit"},{"id":"inspect","name":"Inspect","kind":"inspect"}],"edges":[]}`
	successGraph := `{"nodes":[{"id":"done","name":"Done","kind":"task"}],"edges":[]}`
	gapGraph := `{"nodes":[{"id":"gap","name":"Gap","kind":"task"}],"edges":[]}`
	for _, run := range []struct{ id, taskID, graph string }{
		{"run-legacy-1", "task-active", legacyGraph},
		{"run-success-ok", "task-success", successGraph},
		{"run-success-gap", "task-success-gap", gapGraph},
	} {
		execArgs(taskTx, `
INSERT INTO workflow_runs (id, task_id, version, revision, graph_json, created_at, updated_at)
VALUES (?, ?, '', 1, ?, ?, ?)`, run.id, run.taskID, run.graph, ts, ts)
	}
	for _, nr := range []struct {
		id, run, node, loop, session, status, harness, prev, output string
	}{
		{"nr-legacy-1", "run-legacy-1", "build", "", "sess-build-1", "failed", "legacy-harness-value", "", `{"error":"first attempt failed"}`},
		{"nr-legacy-2", "run-legacy-1", "build", "", "sess-build-2", "running", "", "nr-legacy-1", `{}`},
		{"nr-legacy-review", "run-legacy-1", "review", "", "sess-review-1", "success", "", "", `{"review":"ok"}`},
		{"nr-deploy-1", "run-legacy-1", "deploy", "", "sess-deploy-old", "waiting_user", "", "", `{"old":"deploy-draft"}`},
		{"nr-deploy-2", "run-legacy-1", "deploy", "", "", "queued", "", "nr-deploy-1", `{"last":"deploy-evidence"}`},
		{"nr-verify-a", "run-legacy-1", "verify", "loop-a", "sess-verify-a", "success", "", "", `{}`},
		{"nr-verify-b", "run-legacy-1", "verify", "loop-b", "sess-verify-b", "running", "", "", `{}`},
		{"nr-notify-1", "run-legacy-1", "notify", "", "sess-notify-1", "queued", "", "", `{}`},
		{"nr-audit-1", "run-legacy-1", "audit", "", "sess-audit-1", "waiting_user", "", "", `{}`},
		{"nr-inspect-1", "run-legacy-1", "inspect", "", "sess-inspect-1", "unknown", "", "", `{}`},
		{"nr-gap-1", "run-success-gap", "gap", "", "sess-gap-1", "waiting_user", "", "", `{}`},
		{"nr-done-1", "run-success-ok", "done", "", "sess-done-1", "success", "", "", `{"done":true}`},
	} {
		attempt := 1
		if nr.id == "nr-legacy-2" || nr.id == "nr-deploy-2" {
			attempt = 2
		}
		execArgs(taskTx, `
INSERT INTO workflow_node_runs (id, run_id, node_id, loop_path, iteration, attempt,
	agent, model, session_key, status, input_json, output_json, started_at, finished_at,
	prev_attempt_id, created_at, updated_at, harness)
VALUES (?, ?, ?, ?, 0, ?, 'claude', 'sonnet', ?, ?, '{}', ?, ?, '', ?, ?, ?, ?)`,
			nr.id, nr.run, nr.node, nr.loop, attempt, nr.session, nr.status, nr.output,
			ts, nr.prev, ts, ts, nr.harness)
	}
	for _, activity := range []struct{ id, taskID, body string }{
		{"act-legacy-node-msg", "task-active", "please continue building"},
		{"act-legacy-router-msg", "task-active", "router follow-up"},
		{"act-history-comment", "task-active", "historical comment stays historical"},
	} {
		execArgs(taskTx, `
INSERT INTO task_activities (id, task_id, type, author, role, body, created_at)
VALUES (?, ?, 'user_comment', 'alice', 'user', ?, ?)`,
			activity.id, activity.taskID, activity.body, ts)
	}
	for _, question := range []struct {
		id, taskID, runflowNodeID, sessionKey, toolUseID, status, payload, body, completedAt string
	}{
		{"q-node", "task-active", "nr-legacy-2", "sess-build-2", "tool-q-node", "waiting_user",
			`{"source":"router","questions":[{"id":"deploy_target","question":"Choose target","header":"Deploy","options":[{"label":"staging"},{"id":"prod","label":"production"}],"multiSelect":false,"allowFreeText":false}]}`,
			"question from node", ""},
		{"q-session", "task-unbound", "", "sess-old-unbound-router", "", "waiting_user",
			`{"questions":[{"question":"Pick one","options":["a","b"]}]}`, "question from session", ""},
		{"q-router", "task-paused", "", "", "", "waiting_user",
			`{"question":"Proceed?","options":[{"label":"Yes"},{"label":"No"}]}`, "question from router", ""},
		{"q-body", "task-waiting", "", "", "", "waiting_user", "", "Approve legacy body question?", ""},
		{"q-answered", "task-active", "", "sess-build-2", "", "completed",
			`{"questions":[{"question":"Already done"}]}`, "answered question", ts},
		{"q-stale-answered", "task-active", "", "sess-build-2", "", "waiting_user",
			`{"questions":[{"id":"q_0","question":"Stale answered","options":["a","b"]}],"answers":{"q_0":"a"}}`,
			"stale waiting question with answers", ""},
		{"q-invalid", "task-active", "", "sess-build-2", "", "waiting_user", `{bad json`, "invalid payload", ""},
		{"q-missing-node", "task-success", "nr-missing", "sess-fallback", "tool-fallback", "waiting_user",
			`{"questions":[{"question":"Which fallback?"}]}`, "missing node run", ""},
	} {
		execArgs(taskTx, `
INSERT INTO task_activities (id, task_id, root_id, type, author, role, body, status,
	payload_json, session_key, tool_use_id, node_run_id, completed_at, created_at, updated_at)
VALUES (?, ?, 'root-a', 'question', 'claude', 'agent', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			question.id, question.taskID, question.body, question.status, question.payload,
			question.sessionKey, question.toolUseID, question.runflowNodeID, question.completedAt, ts, ts)
	}
	for _, req := range []struct {
		id, taskID, commentID, rootID, runflowNodeID, sessionKey, message, status string
	}{
		{"req-node-1", "task-active", "act-legacy-node-msg", "root-a", "nr-legacy-2", "sess-build-2", "please continue building", "queued"},
		{"req-router-1", "task-active", "act-legacy-router-msg", "root-a", "", "", "router follow-up", "queued"},
		{"req-consumed-1", "task-active", "act-legacy-consumed", "root-a", "nr-legacy-2", "sess-build-2", "already consumed", "consumed"},
		{"req-unknown-1", "task-active", "act-legacy-unknown", "root-a", "nr-legacy-2", "sess-build-2", "uncertain delivery", "unknown"},
		{"req-missing-node-1", "task-active", "act-legacy-orphan-node", "root-a", "nr-missing", "sess-x", "bad node target", "queued"},
		{"req-terminal-1", "task-failed", "act-legacy-terminal", "root-a", "", "", "queued for failed task", "queued"},
	} {
		execArgs(taskTx, `
INSERT INTO continue_requests (request_id, task_id, comment_id, root_id, node_run_id,
	session_key, message, author, workflow_choice, status, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, 'alice', 'empty', ?, ?, ?)`,
			req.id, req.taskID, req.commentID, req.rootID, req.runflowNodeID, req.sessionKey, req.message, req.status, ts, ts)
	}
	for _, ob := range []struct {
		id, taskID, requestID, runflowNodeID, sessionKey, message, status string
	}{
		{"ob-node-1", "task-active", "req-node-1", "nr-legacy-2", "sess-build-2", "please continue building", "recorded"},
		{"ob-node-1-retry", "task-active", "req-node-1", "nr-legacy-2", "sess-build-2", "please continue building", "recorded"},
		{"ob-router-1", "task-active", "req-router-1", "", "", "router follow-up", "queued"},
		{"ob-consumed-1", "task-active", "req-consumed-1", "nr-legacy-2", "sess-build-2", "already consumed", "consumed"},
		{"ob-unknown-1", "task-active", "req-unknown-1", "nr-legacy-2", "sess-build-2", "uncertain delivery", "unknown"},
		{"ob-missing-node-1", "task-active", "req-missing-node-1", "nr-missing", "sess-x", "bad node target", "recorded"},
		{"ob-terminal-1", "task-failed", "req-terminal-1", "", "", "queued for failed task", "queued"},
	} {
		execArgs(taskTx, `
INSERT INTO outbox_items (id, task_id, request_id, node_run_id, session_key, message, status, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			ob.id, ob.taskID, ob.requestID, ob.runflowNodeID, ob.sessionKey, ob.message, ob.status, ts, ts)
	}
	if err := taskTx.Commit(); err != nil {
		t.Fatalf("commit fixture task transaction: %v", err)
	}
	if err := taskDB.Close(); err != nil {
		t.Fatalf("close fixture task db: %v", err)
	}

	approvalDB := legacyMustOpen(approvalPath)
	approvalTx, err := approvalDB.Begin()
	if err != nil {
		t.Fatalf("begin fixture approval transaction: %v", err)
	}
	defer approvalTx.Rollback()
	execAll(approvalTx, legacyDrillApprovalsDDL)
	insertApproval := func(id, status, kind, payload, precondition, expires string, execution int) {
		execArgs(approvalTx, `
INSERT INTO action_approvals (id, user_id, origin_node, origin_root_id, origin_session,
	origin_task_id, caller_role, caller_agent, reason, target_node, target_root_id,
	action_kind, summary, payload_json, precondition_json, status,
	execution_status, expires_at, created_at, updated_at)
VALUES (?, 'user-1', 'pc-wsl', 'root-a', 'sess-old', 'task-active', 'router', 'claude',
	'legacy approval reason', 'pc-wsl', 'root-a', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, kind, "legacy summary", payload, precondition, status, execution, expires, past, past)
	}
	insertApproval("apr-session-delete", "pending", "session.delete", `{"session_key":"sess-old"}`, `{}`, future, 0)
	insertApproval("apr-task-terminate", "pending", "task.terminate", `{"task_id":"task-active"}`, `{}`, future, 0)
	insertApproval("apr-git-merge", "pending", "git.merge_and_push", `{"branch":"main"}`, `{}`, future, 0)
	insertApproval("apr-expired", "pending", "session.delete", `{"session_key":"sess-old"}`, `{}`, past, 0)
	insertApproval("apr-bad-payload", "pending", "session.delete", `{}`, `{}`, future, 0)
	insertApproval("apr-bad-precondition", "pending", "task.cancel", `{"task_id":"task-active"}`, `{"mystery":"anchor"}`, future, 0)
	insertApproval("apr-executed", "executed", "session.delete", `{"session_key":"sess-old"}`, `{}`, future, 200)
	insertApproval("apr-rejected", "rejected", "task.terminate", `{"task_id":"task-active"}`, `{}`, future, 0)
	if err := approvalTx.Commit(); err != nil {
		t.Fatalf("commit fixture approval transaction: %v", err)
	}
	if err := approvalDB.Close(); err != nil {
		t.Fatalf("close fixture approval db: %v", err)
	}
	return legacyDrillFixture{TaskDBPath: taskPath, ApprovalDBPath: approvalPath}
}
