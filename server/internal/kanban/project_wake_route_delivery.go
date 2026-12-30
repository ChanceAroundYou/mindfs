package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type taskWakeClaimRef struct {
	taskID   string
	effectID string
	side     ProjectCutoverSide
	state    ProjectCutoverClaimState
	evidence string
}

type taskWakeClaimEvidence struct {
	Kind            string             `json:"kind"`
	Side            ProjectCutoverSide `json:"side"`
	RequestID       string             `json:"request_id"`
	Result          string             `json:"result"`
	ReceiptState    ProjectInboxState  `json:"receipt_state,omitempty"`
	TurnID          string             `json:"turn_id,omitempty"`
	ProcessEvidence string             `json:"process_evidence,omitempty"`
	RevokeReason    string             `json:"revoke_reason,omitempty"`
}

func claimTaskWakeGroup(ctx context.Context, store *TaskStore, items []routedTaskWakeRow,
	request string) ([]taskWakeClaimRef, TaskWakeResult, bool, bool, error) {
	var claims []taskWakeClaimRef
	seen := map[string]bool{}
	var resolved TaskWakeResult
	hasResolved := false
	for _, item := range items {
		state := item.route.state
		if state.Binding == (ProjectContext{}) {
			continue
		}
		side := ProjectCutoverSideLegacy
		if item.route.kind == taskWakeRouteProject {
			side = ProjectCutoverSideProject
		}
		key := item.row.TaskID + "\x00" + string(side)
		if seen[key] {
			continue
		}
		seen[key] = true
		var wakeID string
		if side == ProjectCutoverSideProject {
			wakeID = item.row.wakeID
		}
		claim, err := store.ProjectCutover().claimExecution(ctx, ProjectCutoverClaimRequest{
			RootID: store.root.ID, TaskID: item.row.TaskID, Binding: state.Binding,
			ExpectedGeneration: state.Generation, Side: side, EffectID: request,
		}, wakeID)
		if err != nil {
			if taskWakeCutoverHold(err) {
				return nil, 0, false, true, nil
			}
			return nil, 0, false, false, err
		}
		claims = append(claims, taskWakeClaimRef{
			taskID: item.row.TaskID, effectID: request, side: side,
			state: claim.State, evidence: claim.EvidenceJSON,
		})
		if claim.State == ProjectCutoverClaimResolved {
			result, ok := parseTaskWakeClaimResult(claim, request)
			if !ok {
				return nil, 0, false, false, fmt.Errorf(
					"task wake: resolved claim %s/%s has no recognized evidence", claim.TaskID, claim.EffectID)
			}
			if hasResolved && resolved != result {
				return nil, 0, false, false, fmt.Errorf(
					"task wake: resolved claims for %s disagree", request)
			}
			resolved, hasResolved = result, true
		}
	}
	return claims, resolved, hasResolved, false, nil
}

func parseTaskWakeClaimResult(claim ProjectCutoverClaim, request string) (TaskWakeResult, bool) {
	var ev taskWakeClaimEvidence
	if err := json.Unmarshal([]byte(claim.EvidenceJSON), &ev); err != nil {
		return 0, false
	}
	if ev.Kind != "task_wake" || ev.RequestID != request || ev.Side != claim.Side {
		return 0, false
	}
	return taskWakeResultFromLabel(ev.Result)
}

func taskWakeResultLabel(result TaskWakeResult) (string, bool) {
	switch result {
	case TaskWakeBusy:
		return "busy", true
	case TaskWakeDelivered:
		return "delivered", true
	case TaskWakeClosed:
		return "closed", true
	default:
		return "", false
	}
}

func taskWakeResultFromLabel(label string) (TaskWakeResult, bool) {
	switch label {
	case "busy":
		return TaskWakeBusy, true
	case "delivered":
		return TaskWakeDelivered, true
	case "closed":
		return TaskWakeClosed, true
	default:
		return 0, false
	}
}

func taskWakeClaimEvidenceJSON(side ProjectCutoverSide, request string, result TaskWakeResult,
	receipt *ProjectInboxReceipt) (string, error) {
	label, ok := taskWakeResultLabel(result)
	if !ok {
		return "", fmt.Errorf("task wake: result %d cannot settle a cutover claim", result)
	}
	ev := taskWakeClaimEvidence{Kind: "task_wake", Side: side, RequestID: request, Result: label}
	if receipt != nil {
		ev.ReceiptState = receipt.State
		ev.TurnID = receipt.TurnID
		ev.ProcessEvidence = receipt.ProcessEvidence
		ev.RevokeReason = receipt.RevokeReason
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func settleTaskWakeClaims(ctx context.Context, store *TaskStore, claims []taskWakeClaimRef,
	result TaskWakeResult, receipt *ProjectInboxReceipt) error {
	for _, c := range claims {
		if c.state == ProjectCutoverClaimResolved {
			continue
		}
		evidence, err := taskWakeClaimEvidenceJSON(c.side, c.effectID, result, receipt)
		if err != nil {
			return err
		}
		settled, err := store.ProjectCutover().SettleExecution(ctx, ProjectCutoverSettleRequest{
			RootID: store.root.ID, TaskID: c.taskID, EffectID: c.effectID, Side: c.side,
			Outcome: ProjectCutoverOutcomeResolved, EvidenceJSON: evidence,
		})
		if err != nil {
			return err
		}
		if settled.State != ProjectCutoverClaimResolved {
			return fmt.Errorf("task wake: claim %s/%s not resolved after settle", c.taskID, c.effectID)
		}
	}
	return nil
}

func (s *Service) deliverLegacyWakeGroup(ctx context.Context, store *TaskStore,
	rows []taskWakeRow, claims []taskWakeClaimRef, batch TaskWakeBatch, now time.Time,
	deliver TaskWakeDelivery) error {
	result, err := deliver(ctx, batch)
	if err != nil {
		// 错误正文可能含有会话内容。账本只保留错误类别。
		return errors.Join(err, store.settleTaskWakes(
			ctx, rows, batch.RequestID, now, TaskWakeSubmitted, false, "delivery unavailable"))
	}
	switch result {
	case TaskWakeSubmitted:
		return nil
	case TaskWakeBusy, TaskWakeDelivered, TaskWakeClosed:
		if err := settleTaskWakeClaims(ctx, store, claims, result, nil); err != nil {
			return err
		}
		return store.settleTaskWakes(ctx, rows, batch.RequestID, now, result, false, "")
	default:
		return store.settleTaskWakes(ctx, rows, batch.RequestID, now, result, false, "")
	}
}

func (s *Service) deliverProjectWakeGroup(ctx context.Context, store *TaskStore,
	main ProjectContext, rows []taskWakeRow, claims []taskWakeClaimRef, batch TaskWakeBatch,
	now time.Time) error {
	receipt, err := store.ProjectInbox().GetReceipt(ctx, batch.RequestID)
	if err == nil {
		return s.applyProjectWakeReceipt(ctx, store, rows, claims, batch.RequestID, now, receipt)
	}
	if !errors.Is(err, ErrProjectInboxNotFound) {
		return errors.Join(err, store.settleTaskWakes(
			ctx, rows, batch.RequestID, now, TaskWakeSubmitted, false, "delivery unavailable"))
	}
	if _, _, err := s.postProjectTaskEvent(ctx, main, batch, func(tx *sql.Tx) error {
		return checkProjectWakeDelivery(ctx, tx, rows, batch.RequestID)
	}); err != nil {
		if taskWakeProjectPostHold(err) {
			return store.settleTaskWakes(ctx, rows, batch.RequestID, now,
				TaskWakeSubmitted, false, "delivery held")
		}
		return errors.Join(err, store.settleTaskWakes(ctx, rows, batch.RequestID, now,
			TaskWakeSubmitted, false, "delivery unavailable"))
	}
	receipt, err = store.ProjectInbox().GetReceipt(ctx, batch.RequestID)
	if err != nil {
		return errors.Join(err, store.settleTaskWakes(
			ctx, rows, batch.RequestID, now, TaskWakeSubmitted, false, "delivery unavailable"))
	}
	return s.applyProjectWakeReceipt(ctx, store, rows, claims, batch.RequestID, now, receipt)
}

func taskWakeProjectPostHold(err error) bool {
	return errors.Is(err, ErrProjectInboxTargetMismatch) ||
		errors.Is(err, ErrProjectInboxConflict) ||
		errors.Is(err, ErrProjectCutoverTargetMismatch) ||
		errors.Is(err, ErrProjectCutoverBindingMismatch) ||
		errors.Is(err, ErrProjectCutoverFrozen)
}

func (s *Service) applyProjectWakeReceipt(ctx context.Context, store *TaskStore,
	rows []taskWakeRow, claims []taskWakeClaimRef, request string, now time.Time,
	receipt ProjectInboxReceipt) error {
	switch receipt.State {
	case ProjectInboxProcessed:
		if err := settleTaskWakeClaims(ctx, store, claims, TaskWakeDelivered, &receipt); err != nil {
			return err
		}
		return store.settleTaskWakes(ctx, rows, request, now, TaskWakeDelivered, false, "")
	case ProjectInboxRevoked:
		if err := settleTaskWakeClaims(ctx, store, claims, TaskWakeClosed, &receipt); err != nil {
			return err
		}
		return store.settleTaskWakes(ctx, rows, request, now, TaskWakeClosed, false, "")
	case ProjectInboxReceived, ProjectInboxConsumed:
		// 收到或消费都不等于处理：保留原认领，只查原收据，不重复调模型。
		return store.settleTaskWakes(ctx, rows, request, now, TaskWakeSubmitted, false, "")
	default:
		return fmt.Errorf("task wake: unknown project inbox state %q", receipt.State)
	}
}
