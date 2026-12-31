package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	projectref "mindfs/server/internal/controlsync/projectref"
)

type lcActionAgent struct {
	run func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error)
}

func (a *lcActionAgent) RunRouterTurn(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
	return a.run(ctx, req)
}

func (a *lcActionAgent) CloseRouterSession(context.Context, string, string) error { return nil }

type lcActionToolReply struct {
	ActionID     string `json:"action_id"`
	ActionNo     int64  `json:"action_no"`
	State        string `json:"state"`
	Recorded     bool   `json:"recorded"`
	Started      bool   `json:"started"`
	Processed    bool   `json:"processed"`
	RunID        string `json:"run_id"`
	DecisionID   string `json:"decision_id"`
	DecisionVer  int64  `json:"decision_version"`
	TaskID       string `json:"task_id"`
	GraphDigest  string `json:"graph_digest"`
	ResubmitHint bool   `json:"resubmit_suggested"`
}

type lcFakeActionExecutor struct {
	mu           sync.Mutex
	runs         map[string]string
	executeCalls map[string]int
	lookupCalls  map[string]int
	totalExecute int
	loseReceipt  bool
	lookupAbsent bool
	blockEntered chan string
	blockRelease chan struct{}
	lookupHook   func(context.Context, string) (ProjectActionExecutionEvidence, bool, error)
}

func newLCFakeActionExecutor() *lcFakeActionExecutor {
	return &lcFakeActionExecutor{
		runs: map[string]string{}, executeCalls: map[string]int{}, lookupCalls: map[string]int{},
	}
}

func (f *lcFakeActionExecutor) Execute(ctx context.Context, action ProjectAction) (ProjectActionExecutionReceipt, error) {
	f.mu.Lock()
	f.executeCalls[action.ActionID]++
	f.totalExecute++
	entered, release := f.blockEntered, f.blockRelease
	f.mu.Unlock()
	if entered != nil {
		select {
		case entered <- action.ActionID:
		case <-ctx.Done():
			return ProjectActionExecutionReceipt{}, ctx.Err()
		}
		select {
		case <-release:
		case <-ctx.Done():
			return ProjectActionExecutionReceipt{}, ctx.Err()
		}
	}
	f.mu.Lock()
	runID := f.runs[action.ActionID]
	if runID == "" {
		runID = "fake-run-" + action.ActionID
		f.runs[action.ActionID] = runID
	}
	lose := f.loseReceipt
	f.mu.Unlock()
	if lose {
		return ProjectActionExecutionReceipt{}, errors.New("simulated receipt loss after external start")
	}
	return ProjectActionExecutionReceipt{
		Status: ProjectActionExecutionStarted, RunID: runID,
		EvidenceJSON: fmt.Sprintf(`{"run_id":%q}`, runID),
	}, nil
}

func (f *lcFakeActionExecutor) Lookup(ctx context.Context, actionID string) (ProjectActionExecutionEvidence, error) {
	f.mu.Lock()
	f.lookupCalls[actionID]++
	hook, absent := f.lookupHook, f.lookupAbsent
	f.mu.Unlock()
	if hook != nil {
		ev, handled, err := hook(ctx, actionID)
		if err != nil || handled {
			return ev, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if absent {
		return ProjectActionExecutionEvidence{ActionID: actionID, State: ProjectActionExecutionNotFound}, nil
	}
	if runID := f.runs[actionID]; runID != "" {
		return ProjectActionExecutionEvidence{
			ActionID: actionID, State: ProjectActionExecutionStarted, RunID: runID,
			EvidenceJSON: fmt.Sprintf(`{"run_id":%q}`, runID),
		}, nil
	}
	return ProjectActionExecutionEvidence{ActionID: actionID, State: ProjectActionExecutionNotFound}, nil
}

func (f *lcFakeActionExecutor) audit(actionID string) (executed, lookedUp int, runID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.executeCalls[actionID], f.lookupCalls[actionID], f.runs[actionID]
}

func (f *lcFakeActionExecutor) executedTotal() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.totalExecute
}

type lcActionFixture struct {
	svc    *Service
	rs     *RouterService
	rootID string
	ref    projectref.ProjectRef
	store  *TaskStore
	exec   *lcFakeActionExecutor
	tasks  map[string]string
}

func newLCActionFixture(t *testing.T, script func(*lcActionFixture, context.Context, RouterAgentRequest) (RouterAgentResult, error)) *lcActionFixture {
	t.Helper()
	fx := &lcActionFixture{exec: newLCFakeActionExecutor(), tasks: map[string]string{}}
	agent := &lcActionAgent{run: func(ctx context.Context, req RouterAgentRequest) (RouterAgentResult, error) {
		return script(fx, ctx, req)
	}}
	svc, rs, rootID := newLCService(t, agent)
	fx.svc, fx.rs, fx.rootID = svc, rs, rootID
	fx.ref = lcRef(rootID, "project-lc-action", "instance-lc-action")
	fx.store = rs.taskStore()
	historicalRouteFixture(t, fx.store)
	if fx.store == nil {
		t.Fatal("task store unavailable")
	}
	ctx := context.Background()
	if _, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{
		RootID: rootID, Ref: fx.ref, ContextKey: ProjectMainContextKey,
	}); err != nil {
		t.Fatalf("ensure main context: %v", err)
	}
	for _, label := range []string{"task-a", "task-b"} {
		taskID := "task-" + label
		if _, err := fx.store.CreateTask(ctx, Task{ID: taskID, RootID: rootID, Status: StatusPending}, TaskEvent{
			ID: "evt-" + taskID, TaskID: taskID, Type: "lc_action_fixture", CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("create %s: %v", label, err)
		}
		if _, err := rs.EnsureProjectContext(ctx, EnsureProjectContextInput{
			RootID: rootID, Ref: fx.ref, ContextKey: ProjectTaskContextKey(taskID),
			OwnerID: ProjectMainContextKey, TaskID: taskID,
		}); err != nil {
			t.Fatalf("ensure task context %s: %v", label, err)
		}
		fx.tasks[label] = taskID
	}
	return fx
}

func lcFindActionTool(req RouterAgentRequest) (RouterToolSpec, error) {
	for _, tool := range req.Tools {
		if tool.Name == projectActionToolName {
			return tool, nil
		}
	}
	names := make([]string, 0, len(req.Tools))
	for _, tool := range req.Tools {
		names = append(names, tool.Name)
	}
	return RouterToolSpec{}, fmt.Errorf("project action tool %q not exposed; got %v", projectActionToolName, names)
}

func lcActionToolFor(t *testing.T, req RouterAgentRequest) RouterToolSpec {
	t.Helper()
	tool, err := lcFindActionTool(req)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func lcInvokeActionTool(ctx context.Context, tool RouterToolSpec, args map[string]any) (lcActionToolReply, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return lcActionToolReply{}, fmt.Errorf("marshal args: %w", err)
	}
	out, err := tool.Handler(ctx, raw)
	if err != nil {
		return lcActionToolReply{}, err
	}
	var reply lcActionToolReply
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		return lcActionToolReply{}, fmt.Errorf("decode tool reply %q: %w", out, err)
	}
	return reply, nil
}

func lcNotifyActionArgs(seq int, taskID, message string) map[string]any {
	return map[string]any{
		"action_seq": seq,
		"task_id":    taskID,
		"graph": map[string]any{
			"nodes": []any{map[string]any{
				"id": "notify", "kind": NodeKindNotify,
				"params": map[string]any{"message": message},
			}},
		},
	}
}
