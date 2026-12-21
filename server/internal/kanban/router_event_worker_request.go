package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// WorkerRequestPayload is the bounded body of a worker_request event: who asked,
// what they want to do, against which target, and why they cannot self-manage.
type WorkerRequestPayload struct {
	WorkerSessionKey string         `json:"worker_session_key"`
	RunflowNodeID    string         `json:"node_run_id,omitempty"`
	RequestedAction  string         `json:"requested_action"`
	Target           map[string]any `json:"target,omitempty"`
	Params           map[string]any `json:"params,omitempty"`
	Reason           string         `json:"reason"`
}

// RouterEventWorkerRequestInstanceKey gives one escalation request one identity.
func RouterEventWorkerRequestInstanceKey(requestID string) string {
	return "wreq:" + strings.TrimSpace(requestID)
}

// AppendWorkerRequestEvent persists a worker_request event (RunID may be empty
// for direct-activity tasks) and wakes an already-running coordinate router so
// the request is consumed immediately.
//
// router_events 就是这次升级的唯一真值：幂等由 instanceKey 唯一键保证，审计与
// 唤醒证据都在同一条事件行上（payload/turn_id/created_at），不再另写活动影子行。
func (s *Service) AppendWorkerRequestEvent(
	ctx context.Context,
	rootID, taskID, runID, userActivityID string,
	payload WorkerRequestPayload,
) (RouterEvent, error) {
	rootID = strings.TrimSpace(rootID)
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return RouterEvent{}, errors.New("worker request requires a task id")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return RouterEvent{}, err
	}
	if len(raw) > RouterEventMaxPayloadBytes {
		return RouterEvent{}, fmt.Errorf("worker request payload %d bytes exceeds %d", len(raw), RouterEventMaxPayloadBytes)
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return RouterEvent{}, err
	}
	requestID := strings.TrimSpace(userActivityID)
	if requestID == "" {
		requestID = newID("wreq")
	}
	now := time.Now().UTC()
	instanceKey := RouterEventWorkerRequestInstanceKey(requestID)
	event, _, err := NewRouterStore(store.db).InsertEvent(ctx, RouterEvent{
		ID:          newID("revt"),
		RootID:      rootID,
		TaskID:      taskID,
		RunID:       strings.TrimSpace(runID),
		Kind:        RouterEventWorkerRequest,
		InstanceKey: instanceKey,
		// ConsumeRouterEvents 会跳过没有确定性 turn id 的事件；缺了它整条
		// fire-and-yield 升级在协调模式下静默丢失。用 requestID 派生，重试幂等。
		TurnID:         routerEventTurnID(requestID, RouterEventWorkerRequest, instanceKey),
		UserActivityID: strings.TrimSpace(userActivityID),
		PayloadJSON:    string(raw),
		Status:         RouterEventPending,
		CreatedAt:      now,
	})
	if err != nil {
		return RouterEvent{}, err
	}
	s.wakeWorkerRequestRouter(rootID)
	return event, nil
}

// WorkerEscalationFallbackReason reports why a worker request cannot be handed
// to the coordinate router; empty means it can. The gateway may pass either the
// bare router action ("retry_node") or its namespaced form
// ("task.retry_node").
func (s *Service) WorkerEscalationFallbackReason(rootID, requestedAction string) string {
	if s == nil {
		return "router_not_coordinate"
	}
	config := s.RouterConfig()
	if config.ModeForRoot(rootID) != RouterModeCoordinate {
		return "router_not_coordinate"
	}
	// 控制权不再要求 supervision.mode=on：动作能否执行由动作校验与 shadow 干跑
	// 决定，worker 请求照常交给 coordinate Router。
	return ""
}

// WorkerEscalationCoordinate reports whether this worker request can be handed
// to the coordinate router: the root must be in coordinate mode. supervision.mode
// is not part of this decision (control no longer requires supervision=on).
func (s *Service) WorkerEscalationCoordinate(rootID, requestedAction string) bool {
	return s.WorkerEscalationFallbackReason(rootID, requestedAction) == ""
}

// wakeWorkerRequestRouter hands the request to this root's coordinate router.
// RouterServiceForRoot returns nil when the root is not in coordinate mode, so
// non-coordinate roots stay event-only.
func (s *Service) wakeWorkerRequestRouter(rootID string) {
	rs := s.RouterServiceForRoot(strings.TrimSpace(rootID))
	if rs == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_, _ = rs.ConsumeRouterEvents(ctx, time.Now().UTC())
	}()
}

// BuildEventSituationBrief renders the situation brief a coordinate turn would
// see for this event. It is shared with unit tests so the payload whitelist and
// run evidence stay in lockstep with the real turn path.
func BuildEventSituationBrief(ctx context.Context, store *TaskStore, event RouterEvent, cfg RouterConfig) (*SituationBrief, error) {
	if store == nil {
		return nil, errors.New("task store unavailable")
	}
	task, err := store.GetTask(ctx, event.TaskID)
	if err != nil {
		return nil, err
	}
	brief, err := buildSituationBrief(ctx, store, nil, cfg.Normalized(), task, RouterTriggerWorkerRequest, event.UserActivityID)
	if err != nil {
		return nil, err
	}
	if err := attachRouterEventBrief(ctx, store, brief, event); err != nil {
		return nil, err
	}
	return capSituationBrief(brief), nil
}

// applyRouteCreateApproval turns a create_approval action into an L3 approval
// card. It never executes the requested action itself. The approval ledger is
// the visible record of the request (/api/approvals), so no activity shadow is
// written next to it.
func (s *ActivityService) applyRouteCreateApproval(
	ctx context.Context,
	decision *RouterDecision,
	task Task,
	action RouterAction,
) error {
	if s.approvalCreator == nil {
		return ErrApprovalStoreNotReady
	}
	requested := strings.TrimSpace(action.ApprovalAction)
	if requested == "" {
		return errors.New("create_approval requires approval_action")
	}
	if other, _ := action.ApprovalTarget["task_id"].(string); strings.TrimSpace(other) != "" && strings.TrimSpace(other) != task.ID {
		return fmt.Errorf("create_approval cannot target another task %q", other)
	}
	rootID := strings.TrimSpace(task.RootID)
	decisionID := ""
	if decision != nil {
		decisionID = routerApprovalKey(decision, action)
		if rootID == "" {
			rootID = strings.TrimSpace(decision.RootID)
		}
	}
	// 审批账本（含 decisionID 回指 Router 决策）就是这次请求的可见记录。
	if _, err := s.approvalCreator.CreateTaskApproval(ctx, TaskApprovalRequest{
		OriginRootID: rootID,
		OriginTaskID: task.ID,
		CallerRole:   "router",
		CallerAgent:  "router",
		TargetRootID: rootID,
		ActionKind:   requested,
		Summary:      firstNonEmptyString(strings.TrimSpace(action.Summary), "router requests "+requested),
		Reason:       strings.TrimSpace(action.Reason),
		Payload:      action.ApprovalPayload,
		Precondition: action.ApprovalPrecondition,
		DecisionID:   decisionID,
	}); err != nil {
		return err
	}
	return nil
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// WorkerAuditEventType 是 worker 自管写操作的审计事件类型，落在 task_events 上。
const WorkerAuditEventType = "worker_audit"

// AppendWorkerAuditEvent records an audit entry after a worker passes a
// self-managed L2 write with --confirm --reason. It lands in task_events — the
// task timeline a human already reads via TaskDetail.Events — instead of the
// retired activity stream, so the audit stays visible without a shadow row.
func (s *Service) AppendWorkerAuditEvent(
	ctx context.Context,
	rootID, taskID, sessionKey, action, reason string,
) error {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return errors.New("worker audit requires a task id")
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]string{
		"action":      strings.TrimSpace(action),
		"reason":      strings.TrimSpace(reason),
		"session_key": strings.TrimSpace(sessionKey),
		"root_id":     strings.TrimSpace(rootID),
		"actor":       "worker",
	})
	if err != nil {
		return err
	}
	return store.AddEvent(ctx, TaskEvent{
		ID:        newID("tev"),
		TaskID:    taskID,
		Type:      WorkerAuditEventType,
		Payload:   string(payload),
		CreatedAt: time.Now().UTC(),
	})
}
