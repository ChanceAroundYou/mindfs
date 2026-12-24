package kanban

// Project Router 3b 打断/投递执行编排（G-WTQ）。
//
// 持久化准备记录 → 冲突/版本/绑定核对 → 限时打断 → 等待结算 → 复核投递；
// 决定号 + 动作序号幂等，未知效果先查证再决定，不换请求号重试。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type projectInterruptPlan struct {
	Decision  *RouterDecision
	Task      Task
	Action    RouterAction
	Kind      string
	Body      string
	Row       RunflowNode
	Interrupt bool
	Retry     func(ctx context.Context) (RunflowNode, error)
	Deliver   func(ctx context.Context, row RunflowNode) error
}

type projectInterruptCallbacks struct {
	Interrupt func(ctx context.Context) error
}

type projectInterruptOutcome struct {
	Interrupted bool
	Delivered   bool
}

func (s *ActivityService) executeProjectInterrupt(
	ctx context.Context,
	plan projectInterruptPlan,
	cbs projectInterruptCallbacks,
) (projectInterruptOutcome, error) {
	if plan.Decision == nil {
		return projectInterruptOutcome{}, errors.New("project interrupt: decision required")
	}
	rootID, taskID := plan.Task.RootID, plan.Task.ID
	decisionID := strings.TrimSpace(plan.Decision.ID)
	if decisionID == "" {
		return projectInterruptOutcome{}, errors.New("project interrupt: decision id required")
	}
	pi := s.tasks.ProjectInterrupts()
	ins := s.tasks.ProjectInstructions()
	bodyHash := projectInterruptBodyHash(plan.Body)

	rec, found, err := pi.Get(ctx, rootID, taskID, decisionID, plan.Action.Seq)
	if err != nil {
		return projectInterruptOutcome{}, err
	}
	alreadyInterrupted := false
	if !found {
		if err := ins.CheckConflictingAction(ctx, rootID, taskID, decisionID); err != nil {
			return projectInterruptOutcome{}, err
		}
		taskVersion, err := ins.TaskVersion(ctx, rootID, taskID)
		if err != nil {
			return projectInterruptOutcome{}, err
		}
		projectVersion, err := projectDecisionVersionForTask(ctx, s.tasks, rootID, taskID)
		if err != nil {
			return projectInterruptOutcome{}, err
		}
		now := time.Now().UTC()
		rec = ProjectInterruptAction{
			RootID: rootID, TaskID: taskID, DecisionID: decisionID, ActionSeq: plan.Action.Seq,
			ActionKind: plan.Kind, BodyHash: bodyHash, NodeID: plan.Row.NodeID,
			RunflowNodeID: plan.Row.ID, SessionKey: plan.Row.SessionKey,
			BindingVersion: plan.Row.BindingVersion, ExecutionGen: plan.Row.ExecutionGen,
			InstructionSeq: taskVersion, TaskVersion: taskVersion,
			ProjectDecisionVersion: projectVersion,
			ProcessGeneration:      nextProjectInterruptGeneration(),
			State:                  ProjectInterruptStatePrepared,
			CreatedAt:              now, UpdatedAt: now,
		}
		if err := pi.RecordPrepared(ctx, rec); err != nil {
			return projectInterruptOutcome{}, err
		}
	} else {
		if rec.ActionKind != plan.Kind || rec.BodyHash != bodyHash {
			return projectInterruptOutcome{}, fmt.Errorf("%w: action identity mismatch for %s/%d",
				ErrProjectInterruptConflict, decisionID, plan.Action.Seq)
		}
		switch rec.State {
		case ProjectInterruptStateDelivered:
			return projectInterruptOutcome{
				Interrupted: rec.ResultMessage == "interrupted",
				Delivered:   rec.ResultMessage == "queued",
			}, nil
		case ProjectInterruptStateSettledNoop:
			return projectInterruptOutcome{}, nil
		case ProjectInterruptStateStale, ProjectInterruptStateUnknown, ProjectInterruptStateFailed:
			if rec.State == ProjectInterruptStateUnknown {
				if outcome, ok, err := s.reconcileUnknownInterrupt(ctx, pi, &rec); err != nil || ok {
					return outcome, err
				}
				settled, ok, err := s.unknownInterruptSettlement(ctx, &rec)
				if err != nil {
					return projectInterruptOutcome{}, err
				}
				if !ok {
					return projectInterruptOutcome{}, projectInterruptErrorForRecord(rec)
				}
				rec.DurableTurnID = settled.turnID
				alreadyInterrupted = true
			} else {
				return projectInterruptOutcome{}, projectInterruptErrorForRecord(rec)
			}
		}
	}

	if err := ins.CheckConflictingAction(ctx, rootID, taskID, decisionID); err != nil {
		return projectInterruptOutcome{}, err
	}
	if err := s.verifyProjectInterruptVersions(ctx, ins, &rec); err != nil {
		return projectInterruptOutcome{}, err
	}
	row := plan.Row
	if plan.Retry != nil {
		retried, err := plan.Retry(ctx)
		if err != nil {
			return projectInterruptOutcome{}, err
		}
		row = retried
		rec.RunflowNodeID, rec.NodeID = row.ID, row.NodeID
		rec.SessionKey, rec.BindingVersion, rec.ExecutionGen = row.SessionKey, row.BindingVersion, row.ExecutionGen
		rec.UpdatedAt = time.Now().UTC()
		if err := pi.Update(ctx, rec); err != nil {
			return projectInterruptOutcome{}, err
		}
	} else {
		fresh, err := s.tasks.RunflowNodeByID(ctx, rec.RunflowNodeID)
		if err != nil {
			return projectInterruptOutcome{}, s.markProjectInterruptStale(ctx, pi, &rec, "binding_changed",
				fmt.Sprintf("target node %s unreadable: %v", rec.RunflowNodeID, err))
		}
		if !projectInterruptBindingMatches(rec, fresh) {
			return projectInterruptOutcome{}, s.markProjectInterruptStale(ctx, pi, &rec, "binding_changed",
				fmt.Sprintf("expected session=%q version=%d gen=%d, current session=%q version=%d gen=%d",
					rec.SessionKey, rec.BindingVersion, rec.ExecutionGen,
					fresh.SessionKey, fresh.BindingVersion, fresh.ExecutionGen))
		}
		row = fresh
	}
	if alreadyInterrupted {
		return s.finishProjectInterruptAfterSettlement(ctx, plan, ins, pi, &rec)
	}

	if !plan.Interrupt {
		rec.State = ProjectInterruptStateDelivering
		rec.UpdatedAt = time.Now().UTC()
		if err := pi.Update(ctx, rec); err != nil {
			return projectInterruptOutcome{}, err
		}
		if plan.Deliver != nil {
			if err := plan.Deliver(ctx, row); err != nil {
				return projectInterruptOutcome{}, s.failProjectInterruptDelivery(ctx, pi, &rec, err)
			}
			rec.ResultMessage = "queued"
		} else {
			rec.ResultMessage = "noop"
		}
		rec.State = ProjectInterruptStateDelivered
		rec.UpdatedAt = time.Now().UTC()
		if err := pi.Update(ctx, rec); err != nil {
			return projectInterruptOutcome{}, err
		}
		return projectInterruptOutcome{Delivered: plan.Deliver != nil}, nil
	}

	obs, err := s.observeProjectTargetTurn(ctx, plan.Task, row)
	if err != nil {
		return projectInterruptOutcome{}, err
	}
	rec.PriorTurnID = obs.priorTurnID
	if obs.active {
		rec.ActiveTurnToken = obs.activeToken
		rec.ActiveTurnID = obs.activeTurnID
	}
	if obs.settled && !obs.active {
		rec.State = ProjectInterruptStateSettledNoop
		rec.DurableTurnID = obs.priorTurnID
		rec.ResultMessage = "settled"
		rec.UpdatedAt = time.Now().UTC()
		if err := pi.Update(ctx, rec); err != nil {
			return projectInterruptOutcome{}, err
		}
		return projectInterruptOutcome{}, nil
	}
	if cbs.Interrupt == nil {
		return projectInterruptOutcome{}, fmt.Errorf("%w: interrupt callback missing", ErrProjectInterruptConflict)
	}
	rec.State = ProjectInterruptStateInterrupting
	rec.ProcessGeneration = nextProjectInterruptGeneration()
	rec.UpdatedAt = time.Now().UTC()
	if err := pi.Update(ctx, rec); err != nil {
		return projectInterruptOutcome{}, err
	}
	ictx, cancel := context.WithTimeout(ctx, projectInterruptInterruptTimeout)
	interruptErr := cbs.Interrupt(ictx)
	ctxErr := ictx.Err()
	cancel()
	if interruptErr != nil || ctxErr != nil {
		cause := interruptErr
		if cause == nil {
			cause = ctxErr
		}
		if ctxErr != nil || errors.Is(cause, context.DeadlineExceeded) || errors.Is(cause, context.Canceled) {
			_ = s.markProjectInterruptStale(ctx, pi, &rec, "unknown", cause.Error())
			return projectInterruptOutcome{}, fmt.Errorf("%w: %v", ErrProjectInterruptUnknown, cause)
		}
		rec.State = ProjectInterruptStateFailed
		rec.ErrorCode, rec.ErrorText = "interrupt_failed", cause.Error()
		rec.UpdatedAt = time.Now().UTC()
		_ = pi.Update(ctx, rec)
		return projectInterruptOutcome{}, cause
	}
	if after, err := s.tasks.RunflowNodeByID(ctx, rec.RunflowNodeID); err != nil || !projectInterruptBindingMatches(rec, after) {
		return projectInterruptOutcome{}, s.markProjectInterruptStale(ctx, pi, &rec, "binding_changed", "binding changed during interrupt")
	}

	rec.State = ProjectInterruptStateAwaitingSettlement
	rec.UpdatedAt = time.Now().UTC()
	if err := pi.Update(ctx, rec); err != nil {
		return projectInterruptOutcome{}, err
	}
	if plan.Deliver != nil && !s.projectInterruptSkipSettlementWait() {
		settled := s.waitProjectNewSettlement(ctx, plan.Task, row, rec.PriorTurnID)
		if settled.turnID == "" {
			return projectInterruptOutcome{}, s.markProjectInterruptStale(ctx, pi, &rec, "unknown", "interrupt settlement not observed")
		}
		rec.DurableTurnID = settled.turnID
	}
	return s.finishProjectInterruptAfterSettlement(ctx, plan, ins, pi, &rec)
}

func (s *ActivityService) finishProjectInterruptAfterSettlement(
	ctx context.Context,
	plan projectInterruptPlan,
	ins *ProjectInstructionStore,
	pi *ProjectInterruptStore,
	rec *ProjectInterruptAction,
) (projectInterruptOutcome, error) {
	if err := ins.CheckConflictingAction(ctx, rec.RootID, rec.TaskID, rec.DecisionID); err != nil {
		_ = s.markProjectInterruptStale(ctx, pi, rec, "conflict", err.Error())
		return projectInterruptOutcome{}, err
	}
	if err := s.verifyProjectInterruptVersions(ctx, ins, rec); err != nil {
		return projectInterruptOutcome{}, err
	}
	fresh, err := s.tasks.RunflowNodeByID(ctx, rec.RunflowNodeID)
	if err != nil || !projectInterruptBindingMatches(*rec, fresh) {
		return projectInterruptOutcome{}, s.markProjectInterruptStale(ctx, pi, rec, "binding_changed",
			"binding changed during interrupt/settlement recheck")
	}
	if fresh.Status != RunflowNodeRunning {
		return projectInterruptOutcome{}, s.markProjectInterruptStale(ctx, pi, rec, "stale_version",
			fmt.Sprintf("target node is now %s", fresh.Status))
	}
	if plan.Deliver != nil {
		rec.State = ProjectInterruptStateDelivering
		rec.UpdatedAt = time.Now().UTC()
		if err := pi.Update(ctx, *rec); err != nil {
			return projectInterruptOutcome{}, err
		}
		if err := plan.Deliver(ctx, fresh); err != nil {
			return projectInterruptOutcome{}, s.failProjectInterruptDelivery(ctx, pi, rec, err)
		}
		rec.ResultMessage = "queued"
	} else {
		rec.ResultMessage = "interrupted"
	}
	rec.State = ProjectInterruptStateDelivered
	rec.ErrorCode, rec.ErrorText = "", ""
	rec.UpdatedAt = time.Now().UTC()
	if err := pi.Update(ctx, *rec); err != nil {
		return projectInterruptOutcome{}, err
	}
	return projectInterruptOutcome{Interrupted: true, Delivered: plan.Deliver != nil}, nil
}

func projectInterruptBindingMatches(a ProjectInterruptAction, row RunflowNode) bool {
	return a.SessionKey == row.SessionKey && a.BindingVersion == row.BindingVersion && a.ExecutionGen == row.ExecutionGen
}

func (s *ActivityService) verifyProjectInterruptVersions(
	ctx context.Context,
	ins *ProjectInstructionStore,
	rec *ProjectInterruptAction,
) error {
	taskVersion, err := ins.TaskVersion(ctx, rec.RootID, rec.TaskID)
	if err != nil {
		return err
	}
	if taskVersion != rec.TaskVersion || taskVersion != rec.InstructionSeq {
		return s.markProjectInterruptStale(ctx, s.tasks.ProjectInterrupts(), rec, "stale_version",
			fmt.Sprintf("task instruction version %d, expected %d", taskVersion, rec.TaskVersion))
	}
	projectVersion, err := projectDecisionVersionForTask(ctx, s.tasks, rec.RootID, rec.TaskID)
	if err != nil {
		return err
	}
	if projectVersion != rec.ProjectDecisionVersion {
		return s.markProjectInterruptStale(ctx, s.tasks.ProjectInterrupts(), rec, "stale_version",
			fmt.Sprintf("project decision version %d, expected %d", projectVersion, rec.ProjectDecisionVersion))
	}
	return nil
}

func (s *ActivityService) markProjectInterruptStale(
	ctx context.Context,
	pi *ProjectInterruptStore,
	rec *ProjectInterruptAction,
	code, text string,
) error {
	rec.State = ProjectInterruptStateStale
	if code == "unknown" {
		rec.State = ProjectInterruptStateUnknown
	}
	rec.ErrorCode, rec.ErrorText = code, text
	rec.UpdatedAt = time.Now().UTC()
	_ = pi.Update(ctx, *rec)
	if code == "binding_changed" {
		return fmt.Errorf("%w: %s", ErrProjectInterruptBindingChanged, text)
	}
	if code == "conflict" {
		return fmt.Errorf("%w: %s", ErrProjectInterruptConflict, text)
	}
	if code == "unknown" {
		return fmt.Errorf("%w: %s", ErrProjectInterruptUnknown, text)
	}
	return fmt.Errorf("%w: %s", ErrProjectInterruptStale, text)
}

func (s *ActivityService) failProjectInterruptDelivery(
	ctx context.Context,
	pi *ProjectInterruptStore,
	rec *ProjectInterruptAction,
	err error,
) error {
	if errors.Is(err, ErrCommentBindingConflict) {
		return s.markProjectInterruptStale(ctx, pi, rec, "binding_changed", err.Error())
	}
	rec.State = ProjectInterruptStateFailed
	rec.ErrorCode, rec.ErrorText = "delivery_failed", err.Error()
	rec.UpdatedAt = time.Now().UTC()
	_ = pi.Update(ctx, *rec)
	return err
}

func (s *ActivityService) reconcileUnknownInterrupt(
	ctx context.Context,
	pi *ProjectInterruptStore,
	rec *ProjectInterruptAction,
) (projectInterruptOutcome, bool, error) {
	if strings.HasPrefix(rec.ActionKind, "send_to_node") {
		msgID := "route-send:" + rec.DecisionID + ":" + fmt.Sprintf("%d", rec.ActionSeq)
		if msg, err := s.tasks.MessageQueue().GetMessage(ctx, msgID); err == nil && msg.TaskID == rec.TaskID {
			rec.State = ProjectInterruptStateDelivered
			rec.ResultMessage = "queued"
			rec.UpdatedAt = time.Now().UTC()
			return projectInterruptOutcome{Delivered: true}, true, pi.Update(ctx, *rec)
		}
	}
	return projectInterruptOutcome{}, false, nil
}

func (s *ActivityService) unknownInterruptSettlement(ctx context.Context, rec *ProjectInterruptAction) (projectSettlement, bool, error) {
	obs, err := s.latestProjectSettlement(ctx, rec.TaskID, "", rec.SessionKey)
	if err != nil {
		return projectSettlement{}, false, err
	}
	if obs.turnID != "" && obs.turnID != rec.PriorTurnID && !obs.createdAt.Before(rec.CreatedAt) {
		return obs, true, nil
	}
	return projectSettlement{}, false, nil
}

func projectDecisionVersionForTask(ctx context.Context, store *TaskStore, rootID, taskID string) (int64, error) {
	if err := ensureProjectContextSchema(ctx, store.db); err != nil {
		return 0, err
	}
	var projectID, nodeID string
	err := store.db.QueryRowContext(ctx, `
SELECT project_id, node_id FROM project_contexts
WHERE root_id=? AND task_id=? ORDER BY updated_at DESC LIMIT 1`, rootID, taskID).Scan(&projectID, &nodeID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("project interrupt: load project context: %w", err)
	}
	return NewProjectOwnership(store, nodeID, nil).ProjectDecisionVersion(ctx, projectID)
}

type projectTurnObservation struct {
	settled      bool
	priorTurnID  string
	active       bool
	activeToken  string
	activeTurnID string
}

type projectSettlement struct {
	turnID    string
	createdAt time.Time
}

func (s *ActivityService) latestProjectSettlement(ctx context.Context, taskID, runID, sessionKey string) (projectSettlement, error) {
	rows, err := s.tasks.db.QueryContext(ctx, `
SELECT payload_json, created_at FROM router_events
WHERE task_id=? AND kind=? ORDER BY created_at DESC, rowid DESC LIMIT 100`,
		taskID, string(RouterEventTurnSettled))
	if err != nil {
		return projectSettlement{}, fmt.Errorf("project interrupt: load settlements: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var payloadRaw, createdRaw string
		if err := rows.Scan(&payloadRaw, &createdRaw); err != nil {
			return projectSettlement{}, err
		}
		var payload struct {
			SessionKey string `json:"session_key"`
			TurnID     string `json:"turn_id"`
			RunID      string `json:"run_id"`
		}
		if err := json.Unmarshal([]byte(payloadRaw), &payload); err != nil {
			continue
		}
		if strings.TrimSpace(payload.SessionKey) != sessionKey {
			continue
		}
		if runID != "" && payload.RunID != "" && payload.RunID != runID {
			continue
		}
		if strings.TrimSpace(payload.TurnID) == "" {
			continue
		}
		return projectSettlement{turnID: strings.TrimSpace(payload.TurnID), createdAt: parseProjectTime(createdRaw)}, nil
	}
	return projectSettlement{}, rows.Err()
}

func (s *ActivityService) observeProjectTargetTurn(ctx context.Context, task Task, row RunflowNode) (projectTurnObservation, error) {
	obs := projectTurnObservation{}
	settlement, err := s.latestProjectSettlement(ctx, task.ID, row.RunID, row.SessionKey)
	if err != nil {
		return obs, err
	}
	obs.priorTurnID = settlement.turnID
	if inspector := projectActiveTurnInspectorFor(s.tasks.db); inspector != nil {
		token, turnID, active := inspector.ActiveProjectTurn(task.RootID, task.ID, row.SessionKey)
		if active {
			obs.active = true
			obs.activeToken = fmt.Sprintf("%d", token)
			obs.activeTurnID = turnID
			return obs, nil
		}
	}
	if settlement.turnID != "" {
		if row.StartedAt.IsZero() || !settlement.createdAt.Before(row.StartedAt) {
			obs.settled = true
		}
	}
	return obs, nil
}

func (s *ActivityService) projectInterruptSkipSettlementWait() bool {
	svc, ok := s.nodeInterrupter.(*Service)
	return ok && svc.WorkflowNodeCancellerPort == nil
}

func (s *ActivityService) waitProjectNewSettlement(ctx context.Context, task Task, row RunflowNode, priorTurnID string) projectSettlement {
	deadline := time.Now().Add(projectInterruptSettleTimeout)
	for {
		if settlement, err := s.latestProjectSettlement(ctx, task.ID, row.RunID, row.SessionKey); err == nil &&
			settlement.turnID != "" && settlement.turnID != priorTurnID {
			return settlement
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return projectSettlement{}
		}
		select {
		case <-ctx.Done():
			return projectSettlement{}
		case <-time.After(projectInterruptPollInterval):
		}
	}
}
