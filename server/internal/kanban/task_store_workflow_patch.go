package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// workflowRunBoundSnapshotMessage 是运行图编辑的统一拒绝措辞：Run 的图在创建点
// 已完成 {param.*} 绑定，运行期再提交占位符等于把模板写进快照。
const workflowRunBoundSnapshotMessage = "运行图是已绑定快照，请写具体值"

// workflowParamsContainParameterPlaceholder 递归判断节点参数里是否出现任何
// {param. 片段（合法名与畸形片段都算）。运行图不接受占位符。
func workflowParamsContainParameterPlaceholder(params map[string]any) bool {
	raw, err := json.Marshal(params)
	if err != nil {
		return false
	}
	return strings.Contains(string(raw), "{param.")
}

// workflowPatchParameterPlaceholderIssues 检查补丁新提交的节点参数：命中
// {param.*} 时返回 issue，由调用方转成 WorkflowPatchError。
func workflowPatchParameterPlaceholderIssues(patch WorkflowPatch) []WorkflowPatchIssue {
	var issues []WorkflowPatchIssue
	for _, op := range patch.Operations {
		if op.Node == nil || !workflowParamsContainParameterPlaceholder(op.Node.Params) {
			continue
		}
		issues = append(issues, WorkflowPatchIssue{
			OperationID: op.ID,
			NodeID:      op.Node.ID,
			Field:       "params",
			Message:     workflowRunBoundSnapshotMessage,
		})
	}
	return issues
}

func workflowNodeParamsEquivalent(a, b WorkflowNode) bool {
	aj, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bj, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return string(aj) == string(bj)
}

// ApplyWorkflowRunPatch edits only the untriggered part of a run's graph.
// Frozen nodes and their incident edges come from both the run projection and
// the per-attempt NodeRun rows (loop inner nodes only exist in the latter).
func (s *TaskStore) ApplyWorkflowRunPatch(ctx context.Context, taskID, runID string, baseRevision int, patch WorkflowPatch) (*WorkflowRun, WorkflowDiff, error) {
	return s.applyWorkflowRunPatch(ctx, taskID, runID, baseRevision, patch, nil)
}
func (s *TaskStore) applyWorkflowRunPatch(ctx context.Context, taskID, runID string, baseRevision int, patch WorkflowPatch, busy func(string) bool) (*WorkflowRun, WorkflowDiff, error) {
	if strings.TrimSpace(taskID) == "" || strings.TrimSpace(runID) == "" {
		return nil, WorkflowDiff{}, errors.New("task id and workflow run id required")
	}
	run, err := s.WorkflowRunByID(ctx, runID)
	if err != nil {
		return nil, WorkflowDiff{}, err
	}
	if run.TaskID != taskID {
		return nil, WorkflowDiff{}, ErrWorkflowRunNotFound
	}
	if run.Revision != baseRevision {
		return run, WorkflowDiff{}, ErrRunConflict
	}
	if issues := workflowPatchParameterPlaceholderIssues(patch); len(issues) > 0 {
		return run, WorkflowDiff{}, &WorkflowPatchError{Issues: issues}
	}
	frozen, err := s.workflowRunFrozenNodes(ctx, run)
	if err != nil {
		return run, WorkflowDiff{}, err
	}
	rows, err := s.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		return run, WorkflowDiff{}, err
	}
	frozen = runflowPatchFrozen(run.Graph, rows, frozen)
	if editErr := validateRunflowPatchEditability(run.Graph, patch, rows); editErr != nil {
		return run, WorkflowDiff{}, editErr
	}
	graph, diff, issues := ApplyWorkflowPatchToGraph(run.Graph, patch, frozen)
	if len(issues) > 0 {
		return run, diff, &WorkflowPatchError{Issues: issues}
	}
	oldGraph := run.Graph
	run.Graph = graph
	runflowApplyEditResets(run, oldGraph, graph, rows)
	if err := s.saveEditedRun(ctx, run, oldGraph, rows, busy); err != nil {
		return run, diff, err
	}
	return run, diff, nil
}

// ValidateWorkflowRunPatch is the read-only twin of ApplyWorkflowRunPatch. It
// performs the same revision and frozen-history checks but persists nothing.
func (s *TaskStore) ValidateWorkflowRunPatch(ctx context.Context, taskID, runID string, baseRevision int, patch WorkflowPatch) (WorkflowDiff, []WorkflowPatchIssue, error) {
	_, diff, issues, err := s.PreviewWorkflowRunPatch(ctx, taskID, runID, baseRevision, patch)
	if err != nil {
		return diff, issues, err
	}
	if len(issues) > 0 {
		return diff, issues, &WorkflowPatchError{Issues: issues}
	}
	return diff, nil, nil
}

// PreviewWorkflowRunPatch returns the candidate future graph in addition to the
// diff so an authoring gateway can statically dry-run it. It applies the same
// CAS and frozen-history checks as the write path and persists nothing.
func (s *TaskStore) PreviewWorkflowRunPatch(ctx context.Context, taskID, runID string, baseRevision int, patch WorkflowPatch) (WorkflowDefinition, WorkflowDiff, []WorkflowPatchIssue, error) {
	if strings.TrimSpace(taskID) == "" || strings.TrimSpace(runID) == "" {
		return WorkflowDefinition{}, WorkflowDiff{}, nil, errors.New("task id and workflow run id required")
	}
	run, err := s.WorkflowRunByID(ctx, runID)
	if err != nil {
		return WorkflowDefinition{}, WorkflowDiff{}, nil, err
	}
	if run.TaskID != taskID {
		return WorkflowDefinition{}, WorkflowDiff{}, nil, ErrWorkflowRunNotFound
	}
	if run.Revision != baseRevision {
		return WorkflowDefinition{}, WorkflowDiff{}, nil, ErrRunConflict
	}
	if issues := workflowPatchParameterPlaceholderIssues(patch); len(issues) > 0 {
		return WorkflowDefinition{}, WorkflowDiff{}, issues, nil
	}
	frozen, err := s.workflowRunFrozenNodes(ctx, run)
	if err != nil {
		return WorkflowDefinition{}, WorkflowDiff{}, nil, err
	}
	rows, err := s.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		return WorkflowDefinition{}, WorkflowDiff{}, nil, err
	}
	frozen = runflowPatchFrozen(run.Graph, rows, frozen)
	if editErr := validateRunflowPatchEditability(run.Graph, patch, rows); editErr != nil {
		var patchErr *WorkflowPatchError
		if errors.As(editErr, &patchErr) {
			return WorkflowDefinition{}, WorkflowDiff{}, patchErr.Issues, nil
		}
		return WorkflowDefinition{}, WorkflowDiff{}, nil, editErr
	}
	graph, diff, issues := ApplyWorkflowPatchToGraph(run.Graph, patch, frozen)
	return graph, diff, issues, nil
}

// workflowRunFrozenNodes is the single definition of triggered history used by
// both full-graph edits and typed patches.
func (s *TaskStore) workflowRunFrozenNodes(ctx context.Context, run *WorkflowRun) (map[string]bool, error) {
	frozen := run.FrozenNodeIDs()
	// Loop inner nodes never enter the run-level NodeStates projection (they are
	// per-iteration facts), so their history lives only in NodeRun rows. Treat a
	// node with any persisted attempt — and the loop container owning it — as
	// triggered, otherwise deleting an inner node would orphan its records.
	nodeRuns, err := s.ListWorkflowNodeRuns(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	for _, nr := range nodeRuns {
		frozen[nr.NodeID] = true
		if nr.LoopPath != "" {
			frozen[nr.LoopPath] = true
		}
	}
	return frozen, nil
}
