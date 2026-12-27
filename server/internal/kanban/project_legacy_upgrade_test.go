package kanban

import (
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
)

// Frozen copies of the relevant table definitions and archive trigger from
// 27beafa4 (schema, pending_ask, project_wait_schema, project_cutover_schema,
// project_pilot_store). No dependency on a git checkout at test time.
const legacyProjectTables = `
CREATE TABLE IF NOT EXISTS tasks (
	id TEXT PRIMARY KEY,
	task_number INTEGER NOT NULL DEFAULT 0,
	root_id TEXT NOT NULL,
	task_template_id TEXT NOT NULL,
	task_template_name TEXT NOT NULL,
	template_snapshot_json TEXT NOT NULL,
	create_worktree INTEGER NOT NULL DEFAULT 0,
	worktree_branch_mode TEXT NOT NULL DEFAULT '',
	worktree_branch TEXT NOT NULL DEFAULT '',
	current_stage_index INTEGER NOT NULL DEFAULT 0,
	status TEXT NOT NULL DEFAULT 'pending',
	scheduler_admitted INTEGER NOT NULL DEFAULT 0,
	main_session_key TEXT NOT NULL DEFAULT '',
	result_summary TEXT NOT NULL DEFAULT '',
	worktree_root_id TEXT NOT NULL DEFAULT '',
	worktree_path TEXT NOT NULL DEFAULT '',
	worktree_built INTEGER NOT NULL DEFAULT 0,
	labels_json TEXT NOT NULL DEFAULT '[]',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	completed_at TEXT NOT NULL DEFAULT '',
	archived_at TEXT NOT NULL DEFAULT '',
	archive_dismissed_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS task_activities (
	id TEXT NOT NULL,
	task_id TEXT NOT NULL,
	type TEXT NOT NULL DEFAULT 'user_comment',
	author TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL DEFAULT '',
	workflow_choice TEXT NOT NULL DEFAULT 'empty',
	workflow_version_id TEXT NOT NULL DEFAULT '',
	root_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	severity TEXT NOT NULL DEFAULT '',
	class TEXT NOT NULL DEFAULT '',
	session_key TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL DEFAULT '',
	tool_use_id TEXT NOT NULL DEFAULT '',
	run_id TEXT NOT NULL DEFAULT '',
	node_run_id TEXT NOT NULL DEFAULT '',
	reply_to_id TEXT NOT NULL DEFAULT '',
	router_decision_id TEXT NOT NULL DEFAULT '',
	purpose TEXT NOT NULL DEFAULT '',
	ordinal INTEGER NOT NULL DEFAULT 0,
	hidden INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL DEFAULT '',
	completed_at TEXT NOT NULL DEFAULT '',
	last_output_at TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (task_id, id)
);
CREATE TABLE IF NOT EXISTS router_launch_effects (
  decision_id  TEXT NOT NULL,
  seq          INTEGER NOT NULL,
  kind         TEXT NOT NULL,
  started      INTEGER NOT NULL DEFAULT 0,
  activity_id  TEXT NOT NULL DEFAULT '',
  run_id       TEXT NOT NULL DEFAULT '',
  created_at   TEXT NOT NULL,
  started_at   TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (decision_id, seq)
);
CREATE TABLE IF NOT EXISTS pending_asks (
	id TEXT PRIMARY KEY,
	task_id TEXT NOT NULL DEFAULT '',
	runflow_id TEXT NOT NULL DEFAULT '',
	node_id TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL CHECK (source IN ('node', 'router', 'workflow_gate', 'action_gate', 'session')),
	kind TEXT NOT NULL CHECK (kind IN ('question', 'approval')),
	session_key TEXT NOT NULL DEFAULT '',
	tool_call_id TEXT NOT NULL DEFAULT '',
	questions_json TEXT NOT NULL DEFAULT '[]',
	action_target_json TEXT NOT NULL DEFAULT '{}',
	action_kind TEXT NOT NULL DEFAULT '',
	action_payload_json TEXT NOT NULL DEFAULT '{}',
	action_precondition_json TEXT NOT NULL DEFAULT '{}',
	action_summary TEXT NOT NULL DEFAULT '',
	action_reason TEXT NOT NULL DEFAULT '',
	user_id TEXT NOT NULL DEFAULT '',
	origin_node TEXT NOT NULL DEFAULT '',
	root_id TEXT NOT NULL DEFAULT '',
	caller_role TEXT NOT NULL DEFAULT '',
	caller_agent TEXT NOT NULL DEFAULT '',
	caller_origin TEXT NOT NULL DEFAULT '',
	authorized_scope_json TEXT NOT NULL DEFAULT '[]',
	decision_id TEXT NOT NULL DEFAULT '',
	expires_at TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL CHECK (status IN ('pending', 'answering', 'delivered', 'approved', 'executing', 'execution_unknown', 'executed', 'rejected', 'failed', 'cancelled', 'expired', 'invalidated')),
	answer_json TEXT NOT NULL DEFAULT '',
	answer_claim_token TEXT NOT NULL DEFAULT '',
	answer_claimed_by TEXT NOT NULL DEFAULT '',
	answer_claimed_at TEXT NOT NULL DEFAULT '',
	answer_delivered_at TEXT NOT NULL DEFAULT '',
	execution_claim_token TEXT NOT NULL DEFAULT '',
	execution_claimed_by TEXT NOT NULL DEFAULT '',
	execution_claimed_at TEXT NOT NULL DEFAULT '',
	execution_result_json TEXT NOT NULL DEFAULT '{}',
	execution_error TEXT NOT NULL DEFAULT '',
	executed_at TEXT NOT NULL DEFAULT '',
	execution_unknown_at TEXT NOT NULL DEFAULT '',
	execution_unknown_reason TEXT NOT NULL DEFAULT '',
	execution_result_delivered_at TEXT NOT NULL DEFAULT '',
	decided_by TEXT NOT NULL DEFAULT '',
	decided_user_id TEXT NOT NULL DEFAULT '',
	decision_note TEXT NOT NULL DEFAULT '',
	decided_at TEXT NOT NULL DEFAULT '',
	end_reason TEXT NOT NULL DEFAULT '',
	ended_by TEXT NOT NULL DEFAULT '',
	ended_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS project_waits (
  wait_id TEXT PRIMARY KEY,
  root_id TEXT NOT NULL,
  project_id TEXT NOT NULL DEFAULT '',
  session_key TEXT NOT NULL DEFAULT '',
  task_id TEXT NOT NULL DEFAULT '',
  owner_ref TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  mode TEXT NOT NULL CHECK (mode IN ('any','all')),
  paused INTEGER NOT NULL DEFAULT 0 CHECK (paused IN (0,1)),
  status TEXT NOT NULL DEFAULT 'waiting' CHECK (status IN ('waiting','satisfied','exception','cancelled')),
  cursor TEXT NOT NULL DEFAULT '',
  target_json TEXT NOT NULL DEFAULT '{}',
  trigger_source_kind TEXT NOT NULL DEFAULT '',
  trigger_source_id TEXT NOT NULL DEFAULT '',
  trigger_change_version TEXT NOT NULL DEFAULT '',
  trigger_reason TEXT NOT NULL DEFAULT '',
  trigger_evidence_json TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  settled_at TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS project_wait_conditions (
  wait_id TEXT NOT NULL,
  condition_id TEXT NOT NULL,
  position INTEGER NOT NULL DEFAULT 0,
  source_kind TEXT NOT NULL,
  source_id TEXT NOT NULL,
  run_id TEXT NOT NULL DEFAULT '',
  expect TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','satisfied','exception','cancelled')),
  seen_version TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL DEFAULT '',
  evidence_json TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  settled_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (wait_id, condition_id)
);
CREATE TABLE IF NOT EXISTS project_task_cutover_claims (
  root_id TEXT NOT NULL,
  task_id TEXT NOT NULL,
  effect_id TEXT NOT NULL,
  side TEXT NOT NULL CHECK (side IN ('legacy','project')),
  state TEXT NOT NULL CHECK (state IN ('claimed','resolved','unknown')),
  generation INTEGER NOT NULL,
  binding_revision INTEGER NOT NULL,
  binding_hash TEXT NOT NULL,
  evidence_json TEXT NOT NULL DEFAULT '',
  run_id TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  PRIMARY KEY (root_id, task_id, effect_id)
);
CREATE TABLE IF NOT EXISTS project_pilot_registration (
 root_id TEXT PRIMARY KEY, actor_id TEXT NOT NULL, project_id TEXT NOT NULL,
 root_instance TEXT NOT NULL, task_id TEXT NOT NULL, binding_revision INTEGER NOT NULL,
 generation INTEGER NOT NULL, expires_ns INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0);
CREATE TRIGGER IF NOT EXISTS project_pilot_release_on_archive
 AFTER UPDATE OF archived_at ON tasks WHEN NEW.archived_at <> '' AND OLD.archived_at = ''
 BEGIN
  UPDATE project_pilot_registration SET revoked=1
  WHERE root_id=NEW.root_id AND task_id=NEW.id AND revoked=0;
 END;
`

// Each node has its own on-disk database but uses identical task, decision,
// run and request identifiers. Only the pre-effect snapshot may be restored.
func TestProjectLegacyUpgradeTwoNodes(t *testing.T) {
	for _, node := range []string{"home", "edge"} {
		t.Run(node, func(t *testing.T) {
			dir := t.TempDir()
			open := func(name string) *sql.DB {
				db, err := sql.Open("sqlite", filepath.Join(dir, name))
				if err != nil {
					t.Fatal(err)
				}
				db.SetMaxOpenConns(1)
				t.Cleanup(func() { _ = db.Close() })
				return db
			}
			db := open("source.db")
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(legacyProjectTables)
			const at = "2026-12-25T10:00:00Z"
			root := "root-" + node
			exec(`INSERT INTO tasks(id,task_number,root_id,task_template_id,task_template_name,template_snapshot_json,created_at,updated_at)
    VALUES('same-task',296,?,'t','template',?,?,?)`, root, `{"node":"`+node+`"}`, at, at)
			exec(`INSERT INTO task_activities(id,task_id,root_id,body,payload_json,created_at)
    VALUES('msg','same-task',?,?,?,?)`, root, "原文 "+node+"\n[file: .mindfs/upload/截图.png]", `{"file":"截图.png"}`, at)
			exec(`INSERT INTO router_launch_effects(decision_id,seq,kind,started,run_id,created_at,started_at)
    VALUES('decision',0,'run_workflow',1,'run',?,?)`, at, at)
			exec(`INSERT INTO pending_asks(id,task_id,root_id,source,kind,action_payload_json,decision_id,status,created_at,updated_at)
    VALUES('approval','same-task',?,'action_gate','approval',?,'pending-decision','pending',?,?)`, root, `{"node":"`+node+`"}`, at, at)
			exec(`INSERT INTO project_waits(wait_id,root_id,project_id,session_key,owner_ref,mode,cursor,created_at,updated_at)
    VALUES('wait',?,'project','session','task-wake:user','any',?,?,?)`, root, node, at, at)
			exec(`INSERT INTO project_wait_conditions(wait_id,condition_id,source_kind,source_id,created_at,updated_at)
    VALUES('wait','change','task_change','same-task',?,?)`, at, at)
			exec(`INSERT INTO project_task_cutover_claims VALUES(?,'same-task','effect','project','unknown',2,1,?,?,'run',?,?)`,
				root, "binding-"+node, `{"receipt":"`+node+`"}`, at, at)
			exec(`INSERT INTO project_pilot_registration VALUES(?,'actor','project',?,'same-task',1,2,1800000000000000000,?)`, root, node, node == "edge")

			// Compare the original columns by name. Newer versions may add columns.
			snapshots := map[string][][]any{}
			for _, table := range []string{"tasks", "task_activities", "router_launch_effects", "pending_asks", "project_waits", "project_wait_conditions", "project_task_cutover_claims", "project_pilot_registration"} {
				var cols string
				if err := db.QueryRow("SELECT group_concat(name,',') FROM pragma_table_info(?)", table).Scan(&cols); err != nil {
					t.Fatal(err)
				}
				query := "SELECT " + cols + " FROM " + table
				snapshots[query] = projectMigrationRows(t, db, query)
				if len(snapshots[query]) != 1 {
					t.Fatalf("missing fixture for %s", table)
				}
			}
			check := func(pk int) {
				t.Helper()
				var got int
				if err := db.QueryRow("SELECT pk FROM pragma_table_info('project_pilot_registration') WHERE name='task_id'").Scan(&got); err != nil || got != pk {
					t.Fatalf("registration pk=%d want %d: %v", got, pk, err)
				}
				for query, want := range snapshots {
					if rows := projectMigrationRows(t, db, query); !reflect.DeepEqual(rows, want) {
						t.Fatalf("%s changed: %v want %v", query, rows, want)
					}
				}
			}
			check(0)
			exec("VACUUM INTO ?", filepath.Join(dir, "rollback.db"))
			for _, name := range []string{"source.db", "rollback.db"} {
				if name == "rollback.db" {
					db = open(name)
					check(0)
				}
				for range 2 {
					if err := MigrateTaskSchemaKeepingLegacyTables(db); err != nil {
						t.Fatal(err)
					}
					if err := ensurePilotRegistration(t.Context(), db); err != nil {
						t.Fatal(err)
					}
					check(2)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				db = open(name)
				check(2)
				p, found, err := readPilotRegistration(t.Context(), &TaskStore{db: db}, root, "same-task")
				if err != nil || !found || (p == nil) != (node == "edge") {
					t.Fatalf("revocation lost: %+v found=%v err=%v", p, found, err)
				}
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
