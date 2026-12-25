package kanban

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// Project Router 8b 单任务接管后的旧 Router 事件入口护栏（G-WTQ，第十三批）。
//
// runCoordinateEventTurn 在调用旧模型前通过 ProjectCutover.ResolveTask 复核
// 任务当前调度归属；冻结或绑定无法核实时把事件释放回 pending 并按退避重试，
// 不调用旧模型、不把事件落终态。已切给项目负责人且同代主对话可核实时，
// 运行期心跳与 Run 结算由项目侧接管，旧模型不再重复调用；其它事件种类
// （真实用户指示、Worker 求助、停止与回退）保持原路径。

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

func coordinateCutoverBlocksLegacyModel(kind RouterEventKind) bool {
	return kind == RouterEventTurnHeartbeat || kind == RouterEventRunSettled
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
		return coordinateCutoverDecision{action: coordinateCutoverProceed}
	}
	if state.Phase != ProjectCutoverPhaseActive {
		return coordinateCutoverDecision{
			action: coordinateCutoverHold,
			reason: fmt.Sprintf("phase %s at generation %d", state.Phase, state.Generation),
		}
	}
	switch state.Owner {
	case ProjectCutoverSideLegacy:
		return coordinateCutoverDecision{action: coordinateCutoverProceed}
	case ProjectCutoverSideProject:
		if !coordinateCutoverBlocksLegacyModel(event.Kind) {
			return coordinateCutoverDecision{action: coordinateCutoverProceed}
		}
		if _, err := store.ProjectCutover().ResolveMain(ctx, state.Binding); err != nil {
			return coordinateCutoverDecision{action: coordinateCutoverHold, reason: "resolve project main: " + err.Error()}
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
	kanbanLogDebugf("[router/coordinate] cutover.hold event=%s reason=%s", eventID, detail)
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
	if err := s.ensureRouterEventTable(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+routerEventColumns+`
FROM router_events
WHERE status = ? AND `+routerEventDue+`
  AND NOT (COALESCE(last_error, '') LIKE ? AND unixepoch(updated_at) + ? > unixepoch())
ORDER BY created_at ASC, id ASC LIMIT ?`,
		RouterEventPending, routerCutoverHoldPrefix+"%",
		int(routerCutoverHoldBackoff/time.Second), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRouterEvents(rows)
}
