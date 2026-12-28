package kanban

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
)

// Project Router 8b 执行入口接入（G-WTQ）：真实旧/新执行入口共用
// ClaimExecution/SettleExecution，验证冻结、错方、未决、切换、回退、重启。

type lcExecEnv struct {
	t      *testing.T
	dir    string
	root   fs.RootInfo
	store  *TaskStore
	svc    *Service
	rootID string
	taskID string
	ref    projectref.ProjectRef
}

func lcNewExecEnv(t *testing.T) *lcExecEnv {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(TestTaskDBDirEnv, filepath.Join(dir, "db"))
	root := fs.NewRootInfo("root-exec", "root-exec", filepath.Join(dir, "root"))
	binding := lcCutoverDefaultBinding(root.ID, "task-exec", 1)
	main := lcCutoverBindingVariant(root.ID, "", ProjectMainContextKey,
		binding.OwnerID, binding.NodeID, binding.RootInstance, binding.Revision)
	e := &lcExecEnv{t: t, dir: dir, root: root, rootID: root.ID, taskID: binding.TaskID, ref: binding.Ref}
	e.open()
	e.svc.SetWriterGate(NewWriterGate())
	ctx := context.Background()
	if _, err := e.store.CreateTask(ctx, Task{
		ID: e.taskID, RootID: e.rootID, Status: StatusPending, WorktreeRootID: e.rootID,
	}, TaskEvent{ID: "ev-exec-create", TaskID: e.taskID, Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	lcCutoverSeedBinding(t, e.store, binding)
	lcCutoverSeedBinding(t, e.store, main)
	t.Cleanup(func() {
		waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = e.svc.waitAsyncWorkQuiet(waitCtx)
		if e.store != nil {
			_ = e.store.Close()
		}
	})
	return e
}

func (e *lcExecEnv) open() {
	e.t.Helper()
	store, err := NewTaskStore(e.root)
	if err != nil {
		e.t.Fatalf("NewTaskStore: %v", err)
	}
	svc := NewService(testRoots{root: e.root})
	svc.stores = map[string]*TaskStore{e.root.ID: store}
	svc.SetWriterGate(NewWriterGate())
	historicalRouteFixture(e.t, store)
	e.store, e.svc = store, svc
}

func (e *lcExecEnv) reopen() {
	e.t.Helper()
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = e.svc.waitAsyncWorkQuiet(waitCtx)
	cancel()
	if err := e.store.Close(); err != nil {
		e.t.Fatalf("close store: %v", err)
	}
	e.open()
}

func (e *lcExecEnv) cutoverState() ProjectCutoverState {
	e.t.Helper()
	state, err := e.store.ProjectCutover().ResolveTask(context.Background(), e.rootID, e.taskID)
	if err != nil {
		e.t.Fatalf("ResolveTask: %v", err)
	}
	return state
}

func (e *lcExecEnv) freezeOnly() ProjectCutoverState {
	e.t.Helper()
	state := e.cutoverState()
	frozen, err := e.store.ProjectCutover().Freeze(context.Background(), ProjectCutoverRequest{
		RootID: e.rootID, TaskID: e.taskID, Binding: state.Binding, ExpectedGeneration: state.Generation,
	})
	if err != nil {
		e.t.Fatalf("Freeze: %v", err)
	}
	return frozen
}

func (e *lcExecEnv) transitionTo(side ProjectCutoverSide) ProjectCutoverState {
	e.t.Helper()
	frozen := e.freezeOnly()
	req := ProjectCutoverRequest{
		RootID: e.rootID, TaskID: e.taskID, Binding: frozen.Binding, ExpectedGeneration: frozen.Generation,
	}
	var (
		next ProjectCutoverState
		err  error
	)
	if side == ProjectCutoverSideProject {
		next, err = e.store.ProjectCutover().SwitchToProject(context.Background(), req)
	} else {
		next, err = e.store.ProjectCutover().RollbackToLegacy(context.Background(), req)
	}
	if err != nil {
		e.t.Fatalf("transition to %s: %v", side, err)
	}
	return next
}

func (e *lcExecEnv) seedFollowUpInstruction() {
	e.t.Helper()
	at := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := e.store.db.ExecContext(e.t.Context(), `INSERT INTO router_decisions
		(id,task_id,root_id,trigger_kind,turn_id,brief_json,status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, "follow-up", e.taskID, e.rootID, string(RouterTriggerUserMessage),
		"follow-up-turn", `{"trigger":{"user_message":{"id":"follow-up","body":"Run the second stage"}}}`, "done", at, at); err != nil {
		e.t.Fatal(err)
	}
}

func (e *lcExecEnv) seedProjectAction(decisionID string, seq int, message string) ProjectAction {
	e.t.Helper()
	ctx := context.Background()
	graph := WorkflowDefinition{Nodes: []WorkflowNode{{
		ID: "notify", Kind: NodeKindNotify, Params: map[string]any{"message": message},
	}}}
	digest := WorkflowGraphHash(graph)
	payload := projectActionDecisionPayload{
		Version: projectActionPayloadVersion, Ref: e.ref,
		RootID: e.rootID, ProjectID: e.ref.ProjectID, ContextKey: ProjectMainContextKey,
		OwnerID: lcCutoverOwnerID, BindingGeneration: e.ref.Revision,
		ActionSeq: seq, TaskID: e.taskID, GraphDigest: digest,
		SessionMode: RouterSessionModeNew,
		WorkflowVersion: WorkflowVersion{
			WorkflowID: "wf-exec", Version: "v-" + decisionID, Revision: "1", Graph: graph,
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		e.t.Fatalf("marshal payload: %v", err)
	}
	own := NewProjectOwnership(e.store, e.ref.NodeID, nil)
	cur, err := own.ProjectDecisionVersion(ctx, e.ref.ProjectID)
	if err != nil {
		e.t.Fatalf("decision version: %v", err)
	}
	dec, err := own.WriteProjectDecision(ctx, e.ref, ProjectDecisionWrite{
		RequestID: decisionID + ":decision", DecisionID: decisionID,
		ExpectedVersion: cur, Kind: projectActionDecisionKind, PayloadJSON: string(raw),
	})
	if err != nil {
		e.t.Fatalf("WriteProjectDecision: %v", err)
	}
	req := ProjectActionSubmitRequest{
		RootID: e.rootID, ProjectID: e.ref.ProjectID, ContextKey: ProjectMainContextKey,
		DecisionID: decisionID, ActionSeq: seq, TaskID: e.taskID,
		GraphDigest: digest, ExpectedVersion: dec.Version, BindingGeneration: e.ref.Revision,
	}
	action, _, err := normalizeProjectActionSubmitRequest(req)
	if err != nil {
		e.t.Fatalf("normalize action: %v", err)
	}
	if err := own.RecordAuthorizedAction(ctx, e.ref, ProjectAuthorizedAction{
		ActionID: action.ActionID, Scope: projectActionScopeStartWorkflow,
	}); err != nil {
		e.t.Fatalf("RecordAuthorizedAction: %v", err)
	}
	return action
}

func (e *lcExecEnv) projectExecutor() *projectRunflowActionExecutor {
	e.t.Helper()
	exec, err := newProjectRunflowActionExecutor(e.svc, e.store, e.rootID)
	if err != nil {
		e.t.Fatalf("newProjectRunflowActionExecutor: %v", err)
	}
	return exec
}

func lcExecNotifyGraph(message string) WorkflowDefinition {
	return WorkflowDefinition{Nodes: []WorkflowNode{{
		ID: "notify", Kind: NodeKindNotify, Params: map[string]any{"message": message},
	}}}
}

func lcExecRunAction(seq int, message string) RouterAction {
	graph := lcExecNotifyGraph(message)
	return RouterAction{Seq: seq, Kind: RouterActionRunWorkflow, Graph: &graph}
}

func (e *lcExecEnv) legacyDecision(decisionID string, action RouterAction) *RouterDecision {
	return &RouterDecision{
		ID: decisionID, RootID: e.rootID, TaskID: e.taskID,
		TriggerKind: RouterTriggerTurnSettled, Actions: []RouterAction{action},
	}
}

func (e *lcExecEnv) applyLegacy(decisionID string, action RouterAction) error {
	act := NewActivityService(e.store, nil, nil)
	return act.ApplyRouteActions(context.Background(), e.legacyDecision(decisionID, action))
}

func (e *lcExecEnv) runCount() int {
	e.t.Helper()
	runs, err := e.store.ListRunflowsForTask(context.Background(), e.taskID)
	if err != nil {
		e.t.Fatalf("ListRunflowsForTask: %v", err)
	}
	return len(runs)
}

func (e *lcExecEnv) finishRuns() {
	e.t.Helper()
	ctx := context.Background()
	runs, err := e.store.ListRunflowsForTask(ctx, e.taskID)
	if err != nil {
		e.t.Fatalf("ListRunflowsForTask: %v", err)
	}
	for _, run := range runs {
		for _, node := range run.Graph.Nodes {
			if err := e.store.UpsertRunflowNode(ctx, RunflowNode{
				ID: runflowNodeID(run.ID, node.ID, "", 0), RunID: run.ID, NodeID: node.ID,
				Status: RunflowNodeSuccess, FinishedAt: time.Now().UTC(),
			}); err != nil {
				e.t.Fatalf("UpsertRunflowNode: %v", err)
			}
		}
	}
	if err := e.store.UpdateTaskStatus(ctx, e.taskID, StatusPending, false); err != nil {
		e.t.Fatalf("UpdateTaskStatus: %v", err)
	}
}

func (e *lcExecEnv) claimState(effectID string) string {
	e.t.Helper()
	var state string
	err := e.store.db.QueryRowContext(context.Background(), `
SELECT state FROM project_task_cutover_claims WHERE root_id=? AND task_id=? AND effect_id=?`,
		e.rootID, e.taskID, effectID).Scan(&state)
	if err != nil {
		e.t.Fatalf("load claim %s: %v", effectID, err)
	}
	return state
}

func lcExecEffectID(e *lcExecEnv, decisionID string, seq int) string {
	state := e.cutoverState()
	return DeriveProjectActionSubmitID(ProjectActionSubmitRequest{
		RootID: e.rootID, ProjectID: state.Binding.ProjectID,
		ContextKey: state.Binding.ContextKey, DecisionID: decisionID, ActionSeq: seq,
	})
}
