package mindfs

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"
)

// Project ownership is checked before any legacy model decision. Project
// events retain a durable claim until their inbox receipt is processed.

const (
	routerCutoverHoldPrefix  = "project cutover hold:"
	routerCutoverHoldBackoff = 30 * time.Second
)

type coordinateCutoverAction int

const (
	coordinateCutoverProceed coordinateCutoverAction = iota
	coordinateCutoverOwnedByProject
	coordinateCutoverHold
)

type coordinateCutoverDecision struct {
	action coordinateCutoverAction
	reason string
}

func (rs *RouterService) coordinateEventCutoverGate(ctx context.Context, rootID string, event RouterEvent) coordinateCutoverDecision {
	if rs == nil || rs.service == nil {
		return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "router service unavailable"}
	}
	store, err := rs.service.taskStore(rootID)
	if err != nil || store == nil {
		reason := "load task store"
		if err != nil {
			reason += ": " + err.Error()
		}
		return coordinateCutoverDecision{action: coordinateCutoverHold, reason: reason}
	}
	state, err := store.ProjectCutover().ResolveTask(ctx, rootID, event.TaskID)
	if err != nil {
		return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "resolve task: " + err.Error()}
	}
	if !state.Recorded && state.Binding == (ProjectContext{}) {
		if rs.legacyModelForTest {
			return coordinateCutoverDecision{action: coordinateCutoverProceed}
		}
		return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "task awaits project assignment"}
	}
	// Recover a previously claimed project delivery even while cutover is frozen.
	// A freeze blocks new claims but must not strand a receipt awaiting settlement.
	if event.Kind != RouterEventRunSettled && event.Kind != RouterEventTurnHeartbeat {
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "load event claim: " + err.Error()}
		}
		claim, found, err := loadCutoverClaimTx(ctx, tx, rootID, event.TaskID, "router-event:"+event.ID)
		_ = tx.Rollback()
		if err != nil {
			return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "load event claim: " + err.Error()}
		}
		if found {
			if claim.Side != ProjectCutoverSideProject {
				return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "event claim side mismatch"}
			}
			main, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
			if err != nil {
				return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "resolve event main: " + err.Error()}
			}
			ok, err := rs.forwardClaimedCoordinateProjectEvent(ctx, store, main, event, claim)
			if err != nil {
				return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "recover project event: " + err.Error()}
			}
			if !ok {
				return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "waiting for project event receipt"}
			}
			return coordinateCutoverDecision{action: coordinateCutoverOwnedByProject, reason: "project event receipt settled"}
		}
	}
	if state.Phase != ProjectCutoverPhaseActive {
		return coordinateCutoverDecision{
			action: coordinateCutoverHold,
			reason: fmt.Sprintf("phase %s at generation %d", state.Phase, state.Generation),
		}
	}
	switch state.Owner {
	case ProjectCutoverSideLegacy:
		if rs.legacyModelForTest {
			return coordinateCutoverDecision{action: coordinateCutoverProceed}
		}
		return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "task awaits project ownership"}
	case ProjectCutoverSideProject:
		main, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
		if err != nil {
			return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "resolve project main: " + err.Error()}
		}
		if event.Kind == RouterEventScheduledCheck {
			var metadata struct {
				CutoverGeneration int64 `json:"cutover_generation"`
			}
			if json.Unmarshal([]byte(event.PayloadJSON), &metadata) != nil || metadata.CutoverGeneration != state.Generation {
				return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "scheduled check generation is absent or stale"}
			}
		}
		status := rs.service.taskPilotStatus(ctx, main, event.TaskID)
		if !status.Eligible || status.TaskID != event.TaskID || status.CutoverGeneration != state.Generation {
			return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "project task registration is not eligible"}
		}
		if event.Kind == RouterEventRunSettled {
			ok, err := projectSettlementReceived(ctx, store, state, main, event)
			if err != nil {
				return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "verify run receipt: " + err.Error()}
			}
			if !ok {
				return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "waiting for matching project run receipt"}
			}
		}
		if event.Kind != RouterEventRunSettled && event.Kind != RouterEventTurnHeartbeat {
			ok, err := rs.forwardCoordinateProjectEvent(ctx, store, state, main, event)
			if err != nil {
				return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "forward project event: " + err.Error()}
			}
			if !ok {
				return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "waiting for project event receipt"}
			}
		}
		return coordinateCutoverDecision{
			action: coordinateCutoverOwnedByProject,
			reason: fmt.Sprintf("project cutover: %s event owned by project side at generation %d", event.Kind, state.Generation),
		}
	default:
		return coordinateCutoverDecision{
			action: coordinateCutoverHold,
			reason: fmt.Sprintf("unknown owner %q at generation %d", state.Owner, state.Generation),
		}
	}
}

// applyCoordinateCutoverGate 返回 false 表示本回合已在调用旧模型前收口。
func (rs *RouterService) applyCoordinateCutoverGate(ctx context.Context, rootID string, event RouterEvent) bool {
	cutover := rs.coordinateEventCutoverGate(ctx, rootID, event)
	switch cutover.action {
	case coordinateCutoverOwnedByProject:
		rs.completeCoordinatedEvent(ctx, event.ID, RouterEventSkipped, cutover.reason)
		return false
	case coordinateCutoverHold:
		rs.holdCoordinateEventForCutover(ctx, event.ID, cutover.reason)
		return false
	default:
		return true
	}
}

// holdCoordinateEventForCutover 把本回合已领取的事件释放回 pending，不消耗
// attempt 预算，也不写决策行；退避窗口内消费侧不再重复入队。
func (rs *RouterService) holdCoordinateEventForCutover(ctx context.Context, eventID, detail string) {
	if rs == nil || rs.store == nil {
		return
	}
	if err := rs.store.holdCutoverEvent(ctx, eventID, rs.claimerID, detail); err != nil {
		log.Printf("[router/coordinate] cutover.hold.error event=%s err=%v", eventID, err)
		return
	}
	mindfsLogDebugf("[router/coordinate] cutover.hold event=%s reason=%s", eventID, detail)
}

func (s *RouterStore) holdCutoverEvent(ctx context.Context, eventID, owner, detail string) error {
	if err := s.ensureRouterEventTable(); err != nil {
		return err
	}
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return fmt.Errorf("router event id required")
	}
	reason := strings.TrimSpace(detail)
	if reason == "" {
		reason = routerCutoverHoldPrefix
	} else if !strings.HasPrefix(reason, routerCutoverHoldPrefix) {
		reason = routerCutoverHoldPrefix + " " + reason
	}
	now := time.Now().UTC().Format(routerTimeLayout)
	res, err := s.db.ExecContext(ctx, `
UPDATE router_events
SET status = ?, claimed_by = '', claimed_at = '', last_error = ?, updated_at = ?
WHERE id = ? AND status = ? AND claimed_by = ?`,
		RouterEventPending, reason, now, eventID, RouterEventClaimed, strings.TrimSpace(owner))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("router event %s is not claimed by %q", eventID, owner)
	}
	return nil
}

// listPendingCoordinateEvents 在既有到期口径上排除仍在接管退避窗口内的
// pending 事件，避免冻结/未知绑定的事件占满批次限额饿死其它任务。
func (s *RouterStore) listPendingCoordinateEvents(ctx context.Context, limit int) ([]RouterEvent, error) {
	return s.pendingScopedEvents(ctx, limit, false)
}

func (s *RouterStore) pendingScopedEvents(ctx context.Context, limit int, projectOnly bool) ([]RouterEvent, error) {
	filter := ""
	if projectOnly {
		// A root without any cutover has no project events. Avoid creating
		// project tables or scanning queues for such roots on every tick.
		var exists bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type IN ('table','view') AND name='project_task_routes')`).Scan(&exists); err != nil || !exists {
			return nil, err
		}
		filter = ` AND EXISTS (SELECT 1 FROM project_task_routes c
			WHERE c.root_id=router_events.root_id AND c.task_id=router_events.task_id AND c.owner_side='project') `
	}
	if err := s.ensureRouterEventTable(); err != nil {
		return nil, err
	}
	if projectOnly {
		if _, err := s.reclaimScopedEvents(ctx, time.Now().UTC().Add(-routerEventClaimLease), "project claim lease expired", filter); err != nil {
			return nil, err
		}
	}
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+routerEventColumns+`
FROM router_events
WHERE root_id = ? AND status = ? AND `+routerEventDue+filter+`
  AND NOT (COALESCE(last_error, '') LIKE ? AND unixepoch(updated_at) + ? > unixepoch())
ORDER BY created_at ASC, id ASC LIMIT ?`,
		s.routingRoot, RouterEventPending, routerCutoverHoldPrefix+"%",
		int(routerCutoverHoldBackoff/time.Second), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRouterEvents(rows)
}

// 项目主对话存在不代表本次 Run 已有接收方。只有同一代的投递认领与
// 可恢复的项目收件记录都存在，才能退出旧结算路径。处理完成仍由唤醒端核对。
func projectSettlementReceived(ctx context.Context, store *TaskStore, state ProjectCutoverState, main ProjectContext, event RouterEvent) (bool, error) {
	runID := event.RunID
	if runID == "" {
		return false, nil
	}
	attempt := routerSettlementAttempt(event)
	// An unversioned event produced before upgrade may still be awaiting its
	// receipt. Bind it to the current generation only when the timestamps prove
	// that generation had already begun when the event was recorded.
	legacyAttempt := ""
	if attempt == "" && !event.CreatedAt.IsZero() {
		nodes, err := store.ListRunflowNodes(ctx, runID)
		if err != nil {
			return false, err
		}
		current, started := taskWakeExecutionIdentity(nodes)
		if !started.IsZero() && !started.After(event.CreatedAt) {
			legacyAttempt = current
		}
	}
	if err := store.ProjectInbox().ensureSchema(); err != nil {
		return false, err
	}
	rows, err := store.db.QueryContext(ctx, `
SELECT i.payload_json
FROM project_task_cutover_claims c
JOIN project_inbox_messages i ON i.request_id=c.effect_id AND i.root_id=c.root_id
WHERE c.root_id=? AND c.task_id=? AND c.side=? AND c.generation=? AND c.binding_hash=?
AND i.project_id=? AND i.session_key=? AND i.binding_version=? AND i.task_id='' AND i.state<>?`,
		main.RootID, state.TaskID, ProjectCutoverSideProject, state.Generation, projectCutoverBindingDigest(state.Binding),
		main.ProjectID, main.SessionKey, main.Revision, ProjectInboxRevoked)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return false, err
		}
		b, err := parseProjectTaskEventPayload(raw)
		if err != nil || b.RootID != main.RootID || b.ProjectID != main.ProjectID || b.OwnerID != main.OwnerID ||
			b.SessionKey != main.SessionKey || b.NodeID != main.NodeID || b.RootInstance != main.RootInstance || b.Revision != main.Revision {
			continue
		}
		for _, ev := range b.Events {
			if ev.TaskID != state.TaskID || ev.RunID != runID || (ev.Attempt != attempt && (legacyAttempt == "" || ev.Attempt != legacyAttempt)) {
				continue
			}
			switch ev.Reason {
			case "review", "success":
				return true, nil
			}
		}
	}
	return false, rows.Err()
}

// prepareScheduledCutoverEvent preserves receipt recovery even after a task
// ends, while suppressing unclaimed checks for closed tasks.
func (rs *RouterService) prepareScheduledCutoverEvent(ctx context.Context, event RouterEvent) bool {
	if err := ensureProjectCutoverSchema(ctx, rs.taskStore().db); err != nil {
		rs.holdCoordinateEventForCutover(ctx, event.ID, "scheduled claim schema unavailable")
		return false
	}
	var claims int
	err := rs.taskStore().db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_task_cutover_claims WHERE root_id=? AND task_id=? AND effect_id=?`, event.RootID, event.TaskID, "router-event:"+event.ID).Scan(&claims)
	if err != nil {
		rs.holdCoordinateEventForCutover(ctx, event.ID, "scheduled claim lookup failed")
		return false
	}
	if claims != 0 {
		return true
	}
	task, err := rs.taskStore().GetTask(ctx, event.TaskID)
	if err != nil {
		rs.completeCoordinatedEvent(ctx, event.ID, RouterEventFailed, "load scheduled task: "+err.Error())
		return false
	}
	if task.RootID != event.RootID || task.ArchivedAt != "" || isTerminalStatus(task.Status) {
		rs.completeCoordinatedEvent(ctx, event.ID, RouterEventSkipped, "scheduled task no longer active")
		return false
	}
	if strings.HasPrefix(event.InstanceKey, "project-check:") {
		current, err := projectEventRunMatches(ctx, rs.taskStore().db, event.TaskID, event.RunID)
		if err != nil {
			rs.holdCoordinateEventForCutover(ctx, event.ID, "scheduled run lookup failed")
			return false
		}
		if !current {
			rs.completeCoordinatedEvent(ctx, event.ID, RouterEventSkipped, "scheduled run no longer current")
			return false
		}
	}
	return true
}
