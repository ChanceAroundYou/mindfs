package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Project Router 8b 执行入口接入（G-WTQ）：旧 ApplyRouteActions 与项目动作执行端
// 在产生任何副作用前共用同一 ClaimExecution/SettleExecution 协议。effect_id 由
// 任务绑定上下文与稳定决定身份派生，两侧对同一逻辑工作得到同一编号。
const (
	cutoverExecutionEntryLegacy     = "legacy"
	cutoverExecutionEntryProject    = "project"
	cutoverExecutionEvidenceVersion = 1
)

type projectCutoverExecutionEvidence struct {
	Version     int    `json:"version"`
	EffectID    string `json:"effect_id"`
	Side        string `json:"side"`
	Entrypoint  string `json:"entrypoint"`
	DecisionID  string `json:"decision_id"`
	ActionSeq   int    `json:"action_seq"`
	Kind        string `json:"kind"`
	ActionID    string `json:"action_id,omitempty"`
	TaskID      string `json:"task_id"`
	RunID       string `json:"run_id,omitempty"`
	GraphDigest string `json:"graph_digest,omitempty"`
}

type cutoverExecutionIdentity struct {
	EffectID            string
	Side                ProjectCutoverSide
	Entrypoint          string
	DecisionID          string
	ActionSeq           int
	Kind                string
	ActionID            string
	TaskID              string
	ExpectedGraphDigest string
	RequireRun          bool
}

// resolveTaskCutoverBinding 通过共享只读快照入口判定任务是否受项目绑定约束。
// 只有 ResolveTask 返回非空项目绑定才进入认领协议；普通旧任务保持原路。
func resolveTaskCutoverBinding(ctx context.Context, store *TaskStore, rootID, taskID string) (ProjectCutoverState, bool, error) {
	if store == nil || store.db == nil {
		return ProjectCutoverState{}, false, nil
	}
	rootID, taskID = strings.TrimSpace(rootID), strings.TrimSpace(taskID)
	if rootID == "" || taskID == "" {
		return ProjectCutoverState{}, false, nil
	}
	state, err := store.ProjectCutover().ResolveTask(ctx, rootID, taskID)
	if err != nil {
		return ProjectCutoverState{}, false, err
	}
	if strings.TrimSpace(state.Binding.ProjectID) == "" {
		return state, false, nil
	}
	return state, true, nil
}

func deriveCutoverEffectID(binding ProjectContext, decisionID string, seq int) string {
	return DeriveProjectActionSubmitID(ProjectActionSubmitRequest{
		RootID: binding.RootID, ProjectID: binding.ProjectID,
		ContextKey: binding.ContextKey, DecisionID: decisionID, ActionSeq: seq,
	})
}

func claimCutoverExecution(
	ctx context.Context,
	store *TaskStore,
	state ProjectCutoverState,
	side ProjectCutoverSide,
	decisionID string,
	seq int,
) (ProjectCutoverClaim, string, error) {
	decisionID = strings.TrimSpace(decisionID)
	if decisionID == "" {
		return ProjectCutoverClaim{}, "", fmt.Errorf("%w: decision id required", ErrProjectCutoverInvalidRequest)
	}
	effectID := deriveCutoverEffectID(state.Binding, decisionID, seq)
	claim, err := store.ProjectCutover().ClaimExecution(ctx, ProjectCutoverClaimRequest{
		RootID: state.RootID, TaskID: state.TaskID, Binding: state.Binding,
		ExpectedGeneration: state.Generation, Side: side, EffectID: effectID,
	})
	if err != nil {
		return ProjectCutoverClaim{}, "", err
	}
	return claim, effectID, nil
}

func settleCutoverExecution(
	ctx context.Context,
	store *TaskStore,
	state ProjectCutoverState,
	effectID string,
	side ProjectCutoverSide,
	outcome ProjectCutoverOutcome,
	evidenceJSON, runID string,
) error {
	_, err := store.ProjectCutover().SettleExecution(ctx, ProjectCutoverSettleRequest{
		RootID: state.RootID, TaskID: state.TaskID, EffectID: effectID, Side: side,
		Outcome: outcome, EvidenceJSON: evidenceJSON, RunID: runID,
	})
	return err
}

// settleCutoverUnknownWithError 保留原失败原因，并把认领标记为未知以阻止自动解封。
func settleCutoverUnknownWithError(
	ctx context.Context,
	store *TaskStore,
	state ProjectCutoverState,
	effectID string,
	side ProjectCutoverSide,
	cause error,
) error {
	if cause == nil {
		cause = errors.New("project cutover: execution outcome unknown")
	}
	if err := settleCutoverExecution(ctx, store, state, effectID, side,
		ProjectCutoverOutcomeUnknown, "", ""); err != nil {
		return errors.Join(cause, fmt.Errorf("project cutover: record unknown effect %s: %w", effectID, err))
	}
	return cause
}

func verifyCutoverClaimEvidence(
	ctx context.Context,
	store *TaskStore,
	claim ProjectCutoverClaim,
	identity cutoverExecutionIdentity,
) (projectCutoverExecutionEvidence, *Runflow, error) {
	if claim.State != ProjectCutoverClaimResolved {
		return projectCutoverExecutionEvidence{}, nil, fmt.Errorf(
			"%w: effect %s state=%s", ErrProjectCutoverPendingEffects, identity.EffectID, claim.State)
	}
	raw := strings.TrimSpace(claim.EvidenceJSON)
	if raw == "" || !json.Valid([]byte(raw)) {
		return projectCutoverExecutionEvidence{}, nil, fmt.Errorf(
			"%w: effect %s has no valid evidence", ErrProjectCutoverEvidenceMissing, identity.EffectID)
	}
	var ev projectCutoverExecutionEvidence
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		return projectCutoverExecutionEvidence{}, nil, fmt.Errorf(
			"%w: effect %s evidence: %v", ErrProjectCutoverEvidenceMissing, identity.EffectID, err)
	}
	if ev.Version != cutoverExecutionEvidenceVersion || ev.EffectID != identity.EffectID ||
		ev.Side != string(identity.Side) || ev.Entrypoint != identity.Entrypoint ||
		ev.DecisionID != identity.DecisionID || ev.ActionSeq != identity.ActionSeq ||
		ev.Kind != identity.Kind || ev.TaskID != identity.TaskID ||
		(identity.ActionID != "" && ev.ActionID != identity.ActionID) || ev.RunID != claim.RunID {
		return projectCutoverExecutionEvidence{}, nil, fmt.Errorf(
			"%w: effect %s evidence identity mismatch", ErrProjectCutoverEvidenceMissing, identity.EffectID)
	}
	if identity.RequireRun && strings.TrimSpace(claim.RunID) == "" {
		return projectCutoverExecutionEvidence{}, nil, fmt.Errorf(
			"%w: effect %s missing run evidence", ErrProjectCutoverEvidenceMissing, identity.EffectID)
	}
	if strings.TrimSpace(claim.RunID) == "" {
		if strings.TrimSpace(ev.GraphDigest) != "" {
			return projectCutoverExecutionEvidence{}, nil, fmt.Errorf(
				"%w: effect %s has graph digest without run", ErrProjectCutoverEvidenceMissing, identity.EffectID)
		}
		return ev, nil, nil
	}
	run, err := store.RunflowByID(ctx, claim.RunID)
	if err != nil {
		if errors.Is(err, ErrRunflowNotFound) {
			return projectCutoverExecutionEvidence{}, nil, fmt.Errorf(
				"%w: effect %s run %s is missing", ErrProjectCutoverEvidenceMissing, identity.EffectID, claim.RunID)
		}
		return projectCutoverExecutionEvidence{}, nil, fmt.Errorf("project cutover: load evidence run: %w", err)
	}
	if run.TaskID != identity.TaskID {
		return projectCutoverExecutionEvidence{}, nil, fmt.Errorf(
			"%w: run %s belongs to task %s, want %s",
			ErrProjectCutoverEvidenceMissing, run.ID, run.TaskID, identity.TaskID)
	}
	if strings.TrimSpace(run.GraphHash) == "" || ev.GraphDigest != run.GraphHash {
		return projectCutoverExecutionEvidence{}, nil, fmt.Errorf(
			"%w: run %s graph digest %q differs from evidence %q",
			ErrProjectCutoverEvidenceMissing, run.ID, run.GraphHash, ev.GraphDigest)
	}
	if WorkflowGraphHash(run.Graph) != run.GraphHash {
		return projectCutoverExecutionEvidence{}, nil, fmt.Errorf(
			"%w: run %s graph hash does not match stored graph", ErrProjectCutoverEvidenceMissing, run.ID)
	}
	if identity.ExpectedGraphDigest != "" && run.GraphHash != identity.ExpectedGraphDigest {
		return projectCutoverExecutionEvidence{}, nil, fmt.Errorf(
			"%w: run %s graph digest %q != expected %q",
			ErrProjectCutoverEvidenceMissing, run.ID, run.GraphHash, identity.ExpectedGraphDigest)
	}
	return ev, run, nil
}

func marshalCutoverExecutionEvidence(ev projectCutoverExecutionEvidence) (string, error) {
	raw, err := json.Marshal(ev)
	if err != nil {
		return "", fmt.Errorf("project cutover: encode evidence: %w", err)
	}
	return string(raw), nil
}
