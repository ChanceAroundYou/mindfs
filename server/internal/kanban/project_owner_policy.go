package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// Only the project tool dispatcher can select this path, after it has saved
// the exact task, immutable proposal and binding. Generic approval requests,
// delegated sessions and old cards do not acquire the owner's defaults.
const projectOwnerDecision = "project-owner-policy-v1"

func ProjectDecisionActorValid(a PendingAsk) bool {
	return a.DecidedBy == PendingAskActorUser || (a.DecidedBy == PendingAskActorController && a.DecisionNote == projectOwnerDecision && a.CallerRole == "router" && a.Source == PendingAskSourceActionGate)
}

// Positive revisions are legacy lease expirations; negative revisions identify
// a durable owner binding and must still match the current binding exactly.
func projectActionGrantCurrent(revision int64) bool {
	return revision < 0 || (revision > 0 && time.Now().UnixNano() < revision)
}

func routineProjectGraph(g WorkflowDefinition) bool {
	if len(g.Nodes) == 0 {
		return false
	}
	for _, n := range g.Nodes {
		switch n.Kind {
		case "agent", "notify", "human_gate", "condition":
		case "loop":
			var nested WorkflowDefinition
			raw, err := json.Marshal(n.Params["graph"])
			if err != nil || json.Unmarshal(raw, &nested) != nil || !routineProjectGraph(nested) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func routineProjectAction(i ProjectActionIntent, snap projectActionSnapshot) bool {
	if i.PilotExpiresNS >= 0 {
		return false
	}
	if i.Scope == projectActionScopeStartWorkflow {
		p, err := decodeProjectActionPayload(snap.Payload)
		return err == nil && p.TaskID == i.TaskID && routineProjectGraph(p.WorkflowVersion.Graph)
	}
	var p projectCloseoutProposal
	if json.Unmarshal([]byte(snap.Payload), &p) != nil || p.Kind != i.Scope || p.Args.TaskID != i.TaskID {
		return false
	}
	if p.Args.DirectReply {
		return false
	}
	switch i.Scope {
	case "record_acceptance", "request_repair", "complete_task", "archive_task", "schedule_check", "review", "control_node":
		return true
	case "control_run":
		if c := p.Args.Control; c != nil {
			switch c.Mode {
			case "pause", "resume", "answer":
				return true
			case "edit":
				return c.Graph != nil && routineProjectGraph(*c.Graph)
			}
		}
	}
	return false
}

type projectOwnerResult struct {
	ProjectActionSubmitResult
	TaskID string `json:"task_id"`
}

func (r *projectOwnerResult) Error() string { return "project action processed by owner policy" }

// Reuse the same intent, decision, claim and execution checks as a manual
// action. Persist the controller as actor, never a fictitious user approval.
func (s *Service) applyProjectOwnerPolicy(ctx context.Context, store *TaskStore, i ProjectActionIntent, snap projectActionSnapshot) error {
	pilot := s.taskPilot(i.RootID, i.TaskID)
	if pilot == nil || pilot.ActorID != i.ActorID || s.ApprovalUser() != i.ActorID || i.ActorID == "" {
		return ErrProjectActionNotAuthorized
	}
	main, found, err := s.ResolveProjectContext(ctx, i.RootID, i.ProjectID, ProjectMainContextKey)
	if err != nil || !found || i.PilotExpiresNS >= 0 || !s.projectIntentRevisionMatches(ctx, main, pilot, i.PilotExpiresNS) {
		return ErrProjectActionNotAuthorized
	}
	askStore := NewPendingAskStore(store.db)
	id := newID("ask")
	original := pendingAskCreateFromTaskApproval(snap.approval(i), id, i.ActorID, time.Now(), nil, 0)
	a, err := askStore.CreatePendingAsk(ctx, original)
	if err != nil {
		return err
	}
	if a.ID != id {
		if a.Status == PendingAskStatusPending {
			return &projectApprovalRequested{ApprovalID: a.ID, ActionID: i.ActionID, TaskID: i.TaskID}
		}
		if a.Status == PendingAskStatusExecuted && a.ExecutionResult != nil {
			var result ProjectActionSubmitResult
			data, err := json.Marshal(a.ExecutionResult)
			if err == nil && json.Unmarshal(data, &result) == nil && result.ActionID == i.ActionID && result.RunID != "" {
				return &projectOwnerResult{result, i.TaskID}
			}
		}
		return ErrProjectActionSubmitUnknown
	}
	a, err = askStore.DecideApproval(ctx, a.ID, PendingAskDecisionInput{Decision: PendingAskDecisionApprove, ActorRole: PendingAskActorController, ActorUserID: i.ActorID, Note: projectOwnerDecision})
	if err != nil {
		return err
	}
	a, err = askStore.ClaimApprovalExecution(ctx, a.ID, PendingAskExecutionClaim{ActorRole: PendingAskActorController, ClaimedBy: projectOwnerDecision})
	if err != nil {
		return err
	}
	result, runErr := s.ResumeApprovedProjectAction(ctx, a)
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if errors.Is(runErr, ErrProjectActionSubmitUnknown) || errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
		_, err = askStore.MarkApprovalExecutionUnknown(finish, a.ID, PendingAskExecutionUnknownInput{ClaimToken: a.ExecutionClaimToken, Reason: runErr.Error()})
		return errors.Join(runErr, err)
	}
	completion := PendingAskExecutionCompletion{ClaimToken: a.ExecutionClaimToken, Succeeded: runErr == nil}
	if runErr != nil {
		completion.Error = runErr.Error()
	} else {
		completion.Result = map[string]any{"action_id": result.ActionID, "run_id": result.RunID, "state": string(result.State), "started": result.Started, "processed": result.Processed}
	}
	_, err = askStore.CompleteApprovalExecution(finish, a.ID, completion)
	if runErr != nil || err != nil {
		return errors.Join(runErr, err)
	}
	return &projectOwnerResult{result, i.TaskID}
}
