package kanban

import (
	"context"
	"errors"
	"testing"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
)

const (
	lcCutoverTaskID     = "task-cut"
	lcCutoverProjectID  = "proj-cut"
	lcCutoverOwnerID    = "owner-cut"
	lcCutoverNodeID     = "node-cut"
	lcCutoverInstanceID = "instance-cut"
)

// lcCutoverEnv 是一套隔离的单节点任务库现场：一个权威任务、一个完整
// ProjectContext 绑定，以及可关闭重开的同一 SQLite 文件（模拟重启）。
type lcCutoverEnv struct {
	t       *testing.T
	ctx     context.Context
	dir     string
	root    fs.RootInfo
	store   *TaskStore
	binding ProjectContext
}

func lcCutoverBindingVariant(rootID, taskID, contextKey, ownerID, nodeID, instance string, revision int64) ProjectContext {
	projectID := lcCutoverProjectID
	return ProjectContext{
		ProjectID: projectID, ContextKey: contextKey, OwnerID: ownerID,
		NodeID: nodeID, RootID: rootID, RootInstance: instance, Revision: revision,
		TaskID: taskID, SessionKey: RouterSessionKeyForProjectContext(projectID, contextKey),
		Ref: projectref.ProjectRef{
			ProjectID: projectID, NodeID: nodeID, RootID: rootID,
			RootInstance: instance, Revision: revision,
		},
	}
}

func lcCutoverDefaultBinding(rootID, taskID string, revision int64) ProjectContext {
	return lcCutoverBindingVariant(rootID, taskID, ProjectTaskContextKey(taskID),
		lcCutoverOwnerID, lcCutoverNodeID, lcCutoverInstanceID, revision)
}

func lcCutoverNewEnv(t *testing.T) *lcCutoverEnv {
	t.Helper()
	dir := t.TempDir()
	root := fs.NewRootInfo("root-cut", "root-cut", dir+"/root")
	store := lcOpenOwnershipStore(t, dir+"/db", root)
	historicalRouteFixture(t, store)
	return &lcCutoverEnv{
		t: t, ctx: context.Background(), dir: dir, root: root, store: store,
		binding: lcCutoverDefaultBinding(root.ID, lcCutoverTaskID, 1),
	}
}

func (e *lcCutoverEnv) createTask(taskID, status string) {
	e.t.Helper()
	if _, err := e.store.CreateTask(e.ctx, Task{
		ID: taskID, RootID: e.root.ID, Status: status, WorktreeRootID: e.root.ID,
	}, TaskEvent{ID: "ev-" + taskID, TaskID: taskID, Type: "created"}); err != nil {
		e.t.Fatalf("CreateTask(%s): %v", taskID, err)
	}
}

func (e *lcCutoverEnv) setup(status string) *lcCutoverEnv {
	e.t.Helper()
	e.createTask(lcCutoverTaskID, status)
	lcCutoverSeedBinding(e.t, e.store, e.binding)
	return e
}

func (e *lcCutoverEnv) reopen() *ProjectCutoverStore {
	e.t.Helper()
	if err := e.store.Close(); err != nil {
		e.t.Fatalf("close store: %v", err)
	}
	e.store = lcOpenOwnershipStore(e.t, e.dir+"/db", e.root)
	historicalRouteFixture(e.t, e.store)
	return e.store.ProjectCutover()
}

func (e *lcCutoverEnv) co() *ProjectCutoverStore { return e.store.ProjectCutover() }

func (e *lcCutoverEnv) query(binding ProjectContext) ProjectCutoverQuery {
	return ProjectCutoverQuery{RootID: e.root.ID, TaskID: lcCutoverTaskID, Binding: binding}
}

func (e *lcCutoverEnv) req(binding ProjectContext, generation int64) ProjectCutoverRequest {
	return ProjectCutoverRequest{
		RootID: e.root.ID, TaskID: lcCutoverTaskID, Binding: binding, ExpectedGeneration: generation,
	}
}

func (e *lcCutoverEnv) claimReq(binding ProjectContext, generation int64, side ProjectCutoverSide, effectID string) ProjectCutoverClaimRequest {
	return ProjectCutoverClaimRequest{
		RootID: e.root.ID, TaskID: lcCutoverTaskID, Binding: binding,
		ExpectedGeneration: generation, Side: side, EffectID: effectID,
	}
}

func (e *lcCutoverEnv) settleReq(side ProjectCutoverSide, effectID string, outcome ProjectCutoverOutcome, evidence, runID string) ProjectCutoverSettleRequest {
	return ProjectCutoverSettleRequest{
		RootID: e.root.ID, TaskID: lcCutoverTaskID, EffectID: effectID, Side: side,
		Outcome: outcome, EvidenceJSON: evidence, RunID: runID,
	}
}

func lcCutoverRebind(t *testing.T, store *TaskStore, old, next ProjectContext) {
	t.Helper()
	ctx := context.Background()
	if _, err := store.db.ExecContext(ctx, `
UPDATE project_contexts SET task_id = ''
WHERE root_id = ? AND task_id = ? AND NOT (project_id = ? AND context_key = ?)`,
		old.RootID, old.TaskID, next.ProjectID, next.ContextKey); err != nil {
		t.Fatalf("clear old task binding: %v", err)
	}
	lcCutoverSeedBinding(t, store, next)
}

func lcCutoverAddRun(t *testing.T, store *TaskStore, taskID, runID, nodeStatus string) {
	t.Helper()
	ctx := context.Background()
	run := &Runflow{
		ID: runID, TaskID: taskID, Version: "wf:cutover", Revision: 1,
		Graph:      wfDef(wfNode("agent-1", NodeKindAgent)),
		NodeStates: map[string]string{"agent-1": nodeStatus},
	}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflowAndSetEngine(%s): %v", runID, err)
	}
	if err := store.UpsertRunflowNode(ctx, RunflowNode{
		ID: runID + ":agent-1::1:1", RunID: runID, NodeID: "agent-1",
		Status: nodeStatus, FinishedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpsertRunflowNode(%s): %v", runID, err)
	}
}

func lcCutoverSetTaskStatus(t *testing.T, store *TaskStore, taskID, status string) {
	t.Helper()
	if err := store.UpdateTaskStatus(context.Background(), taskID, status, false); err != nil {
		t.Fatalf("UpdateTaskStatus(%s): %v", taskID, err)
	}
}

func lcCutoverExpectErr(t *testing.T, label string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("%s: err=%v, want %v", label, err, want)
	}
}

func lcCutoverSeedBinding(t *testing.T, store *TaskStore, c ProjectContext) {
	t.Helper()
	ctx := context.Background()
	if err := ensureProjectContextSchema(ctx, store.db); err != nil {
		t.Fatalf("ensureProjectContextSchema: %v", err)
	}
	if err := putProjectOwnerUnique(ctx, store, c.Ref, c.OwnerID); err != nil {
		t.Fatalf("putProjectOwnerUnique: %v", err)
	}
	_, err := store.db.ExecContext(ctx, `
INSERT INTO project_contexts(
  project_id, context_key, owner_id, node_id, root_id, root_instance, revision,
  task_id, session_key, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, '2026-12-25T00:00:00Z', '2026-12-25T00:00:00Z')
ON CONFLICT(project_id, context_key) DO UPDATE SET
  owner_id=excluded.owner_id, node_id=excluded.node_id, root_id=excluded.root_id,
  root_instance=excluded.root_instance, revision=excluded.revision,
  task_id=excluded.task_id, session_key=excluded.session_key, updated_at=excluded.updated_at`,
		c.ProjectID, c.ContextKey, c.OwnerID, c.NodeID, c.RootID, c.RootInstance,
		c.Revision, c.TaskID, c.SessionKey)
	if err != nil {
		t.Fatalf("seed project context: %v", err)
	}
}

func lcCutoverRowCount(t *testing.T, store *TaskStore, query string, args ...any) int {
	t.Helper()
	var n int
	if err := store.db.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("row count %q: %v", query, err)
	}
	return n
}
