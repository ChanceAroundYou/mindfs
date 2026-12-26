package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// forwardCoordinateProjectEvent uses the event ID as an idempotency key. The
// unresolved cutover claim prevents a rollback from racing the project receipt.
func (rs *RouterService) forwardCoordinateProjectEvent(ctx context.Context, store *TaskStore, state ProjectCutoverState, main ProjectContext, event RouterEvent) (bool, error) {
	request := "router-event:" + event.ID
	claim, err := store.ProjectCutover().ClaimExecution(ctx, ProjectCutoverClaimRequest{
		RootID: event.RootID, TaskID: event.TaskID, Binding: state.Binding,
		ExpectedGeneration: state.Generation, Side: ProjectCutoverSideProject, EffectID: request,
	})
	if err != nil {
		return false, err
	}
	return rs.forwardClaimedCoordinateProjectEvent(ctx, store, main, event, claim)
}

func (rs *RouterService) forwardClaimedCoordinateProjectEvent(ctx context.Context, store *TaskStore, main ProjectContext, event RouterEvent, claim ProjectCutoverClaim) (bool, error) {
	request := "router-event:" + event.ID
	if claim.State == ProjectCutoverClaimResolved {
		var evidence struct {
			RequestID string `json:"request_id"`
			State     string `json:"state"`
		}
		if json.Unmarshal([]byte(claim.EvidenceJSON), &evidence) != nil || evidence.RequestID != request || evidence.State != string(ProjectInboxProcessed) {
			return false, errors.New("unrecognized event claim evidence")
		}
		return true, nil
	}
	var payload struct {
		NodeRunID       string `json:"node_run_id"`
		SessionKey      string `json:"session_key"`
		Excerpt         string `json:"excerpt"`
		Reason          string `json:"reason"`
		Error           string `json:"error"`
		RequestedAction string `json:"requested_action"`
		ActionID        string `json:"action_id"`
		Status          string `json:"status"`
	}
	_ = json.Unmarshal([]byte(event.PayloadJSON), &payload)
	if payload.NodeRunID == "" && event.Kind == RouterEventTurnSettled {
		node, err := routerEventRunflowNodeForSession(ctx, store, event.RunID, payload.SessionKey)
		if err != nil {
			return false, err
		}
		if node != nil {
			payload.NodeRunID = node.ID
		}
	}
	summary, _ := redactRouterReadContent(strings.TrimSpace(strings.Join([]string{event.Summary, payload.RequestedAction, payload.ActionID, payload.Status, payload.Reason, payload.Excerpt, payload.Error}, " ")))
	r := []rune(summary)
	if len(r) > 500 {
		summary = string(r[:500]) + "…"
	}
	batch := TaskWakeBatch{RootID: event.RootID, RequestID: request, Events: []TaskWakeEvent{{
		RootID: event.RootID, TaskID: event.TaskID, RunID: event.RunID,
		Reason: "router_event:" + string(event.Kind), EventID: event.ID, NodeRunID: payload.NodeRunID, Summary: summary,
	}}}
	// Replay checks the persisted payload and binding before trusting the receipt.
	if _, _, err := rs.service.PostProjectTaskEvent(ctx, main, batch); err != nil {
		return false, err
	}
	receipt, err := store.ProjectInbox().GetReceipt(ctx, request)
	if err != nil {
		return false, err
	}
	if receipt.State != ProjectInboxProcessed {
		return false, nil
	}
	evidence, err := json.Marshal(struct {
		RequestID string `json:"request_id"`
		State     string `json:"state"`
	}{request, string(receipt.State)})
	if err != nil {
		return false, err
	}
	settled, err := store.ProjectCutover().SettleExecution(ctx, ProjectCutoverSettleRequest{
		RootID: event.RootID, TaskID: event.TaskID, EffectID: request, Side: ProjectCutoverSideProject,
		Outcome: ProjectCutoverOutcomeResolved, EvidenceJSON: string(evidence),
	})
	if err != nil {
		return false, err
	}
	if settled.State != ProjectCutoverClaimResolved {
		return false, fmt.Errorf("project event claim not resolved")
	}
	return true, nil
}
