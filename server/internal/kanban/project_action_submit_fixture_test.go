package kanban

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// lcSubmitFakeExecutor 是隔离单动作提交测试用的假外部执行端：
// Execute 按动作号只读登记实际 Run ID 与处理证据；Lookup 只读查询，不产生副作用。
type lcSubmitFakeExecutor struct {
	mu                 sync.Mutex
	execCalls          int
	lookupCalls        int
	evidence           map[string]ProjectActionExecutionEvidence
	receiptState       ProjectActionExecutionState
	loseReceipt        bool
	lookupErrWhenFound error
	runPrefix          string
	nextRun            int
}

func newLCSubmitFakeExecutor() *lcSubmitFakeExecutor {
	return &lcSubmitFakeExecutor{
		evidence:     map[string]ProjectActionExecutionEvidence{},
		receiptState: ProjectActionExecutionStarted,
		runPrefix:    "run-fake",
	}
}

func (f *lcSubmitFakeExecutor) setReceiptState(state ProjectActionExecutionState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.receiptState = state
}

func (f *lcSubmitFakeExecutor) setLoseReceipt(lose bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loseReceipt = lose
}

func (f *lcSubmitFakeExecutor) setLookupErrWhenFound(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookupErrWhenFound = err
}

func (f *lcSubmitFakeExecutor) setEvidence(actionID string, ev ProjectActionExecutionEvidence) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.evidence[actionID] = ev
}

func (f *lcSubmitFakeExecutor) executeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.execCalls
}

func (f *lcSubmitFakeExecutor) lookupCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lookupCalls
}

func (f *lcSubmitFakeExecutor) Execute(ctx context.Context, action ProjectAction) (ProjectActionExecutionReceipt, error) {
	if err := ctx.Err(); err != nil {
		return ProjectActionExecutionReceipt{}, err
	}
	f.mu.Lock()
	f.execCalls++
	state := f.receiptState
	if state == "" {
		state = ProjectActionExecutionStarted
	}
	var ev ProjectActionExecutionEvidence
	switch state {
	case ProjectActionExecutionRecorded:
		ev = ProjectActionExecutionEvidence{ActionID: action.ActionID, State: ProjectActionExecutionRecorded}
	case ProjectActionExecutionStarted, ProjectActionExecutionProcessed:
		f.nextRun++
		runID := fmt.Sprintf("%s-%d", f.runPrefix, f.nextRun)
		ev = ProjectActionExecutionEvidence{
			ActionID: action.ActionID, State: state, RunID: runID,
			EvidenceJSON: fmt.Sprintf(`{"action_id":%q,"run_id":%q,"handled":true}`, action.ActionID, runID),
		}
	default:
		f.mu.Unlock()
		return ProjectActionExecutionReceipt{}, fmt.Errorf("fake executor: unsupported state %q", state)
	}
	f.evidence[action.ActionID] = ev
	lost := f.loseReceipt
	f.mu.Unlock()
	receipt := ProjectActionExecutionReceipt{
		Status: ev.State, RunID: ev.RunID, EvidenceJSON: ev.EvidenceJSON,
	}
	if lost {
		return receipt, errors.New("fake executor: receipt lost after external effect")
	}
	return receipt, nil
}

func (f *lcSubmitFakeExecutor) Lookup(ctx context.Context, actionID string) (ProjectActionExecutionEvidence, error) {
	if err := ctx.Err(); err != nil {
		return ProjectActionExecutionEvidence{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookupCalls++
	if ev, ok := f.evidence[actionID]; ok {
		if f.lookupErrWhenFound != nil {
			return ProjectActionExecutionEvidence{}, f.lookupErrWhenFound
		}
		return ev, nil
	}
	return ProjectActionExecutionEvidence{ActionID: actionID, State: ProjectActionExecutionNotFound}, nil
}

func lcSubmitAllowGate() ProjectActionSubmitGate {
	return ProjectActionSubmitGate{
		Authorize:    func(context.Context, ProjectAction) error { return nil },
		Dependencies: func(context.Context, ProjectAction) error { return nil },
		Revoked:      func(context.Context, ProjectAction) (bool, error) { return false, nil },
	}
}

func lcSubmitRequest(decisionID string, seq int, taskID, graphDigest string) ProjectActionSubmitRequest {
	return ProjectActionSubmitRequest{
		RootID: "root-submit", ProjectID: "project-submit", ContextKey: "context-project",
		DecisionID: decisionID, ActionSeq: seq, TaskID: taskID, GraphDigest: graphDigest,
		ExpectedVersion: 7, BindingGeneration: 3,
	}
}
