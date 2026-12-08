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
	NodeRunID        string         `json:"node_run_id,omitempty"`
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
// for direct-activity tasks), writes a visible system activity row, and wakes an
// already-running coordinate router so the request is consumed immediately.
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
	event, inserted, err := NewRouterStore(store.db).InsertEvent(ctx, RouterEvent{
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
	if inserted {
		body := "[Worker 升级请求] " + strings.TrimSpace(payload.RequestedAction)
		if reason := strings.TrimSpace(payload.Reason); reason != "" {
			body += ": " + reason
		}
		activity := &TaskActivity{
			ID:         newID("act"),
			TaskID:     taskID,
			RootID:     rootID,
			Type:       ActivityTypeSystemEvent,
			Author:     "system",
			Role:       "system",
			Body:       body,
			SessionKey: strings.TrimSpace(payload.WorkerSessionKey),
			CreatedAt:  now,
		}
		if err := NewActivityStore(store.db).Insert(ctx, activity); err != nil {
			return RouterEvent{}, err
		}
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
	if supervisionIsWriteAction(workerEscalationRouterAction(requestedAction)) &&
		config.Supervision.Normalized().Mode != RouterSupervisionOn {
		return "router_supervision_disabled"
	}
	return ""
}

// WorkerEscalationCoordinate reports whether this worker request can be handed
// to the coordinate router: the root must be in coordinate mode, and actions
// that need supervision additionally require supervision to be on.
func (s *Service) WorkerEscalationCoordinate(rootID, requestedAction string) bool {
	return s.WorkerEscalationFallbackReason(rootID, requestedAction) == ""
}

// workerEscalationRouterAction accepts both "retry_node" and the gateway's
// "task.retry_node" spelling and returns the router action kind.
func workerEscalationRouterAction(requestedAction string) RouterActionKind {
	return RouterActionKind(strings.TrimPrefix(strings.TrimSpace(requestedAction), "task."))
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
// card. It never executes the requested action itself.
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
		decisionID = strings.TrimSpace(decision.ID)
		if rootID == "" {
			rootID = strings.TrimSpace(decision.RootID)
		}
	}
	approvalID, err := s.approvalCreator.CreateTaskApproval(ctx, TaskApprovalRequest{
		OriginRootID: rootID,
		OriginTaskID: task.ID,
		CallerRole:   "router",
		CallerAgent:  "router",
		TargetRootID: rootID,
		ActionKind:   requested,
		Summary:      firstNonEmptyString(strings.TrimSpace(action.Summary), "router requests "+requested),
		Reason:       strings.TrimSpace(action.Reason),
		Payload:      action.ApprovalPayload,
		DecisionID:   decisionID,
	})
	if err != nil {
		return err
	}
	if s.activities != nil {
		body := "[待审批] " + requested + ": " + firstNonEmptyString(strings.TrimSpace(action.Summary), strings.TrimSpace(action.Reason))
		if id := strings.TrimSpace(approvalID); id != "" {
			body += " (approval_id=" + id + ")"
		}
		if err := s.activities.Insert(ctx, &TaskActivity{
			ID:        newID("act"),
			TaskID:    task.ID,
			RootID:    rootID,
			Type:      ActivityTypeSystemEvent,
			Author:    "system",
			Role:      "system",
			Body:      body,
			CreatedAt: time.Now().UTC(),
		}); err != nil {
			return err
		}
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

// AppendWorkerAuditActivity records a visible audit row after a worker passes a
// self-managed L2 write with --confirm --reason. The row lives in the task
// activity stream so a human can see exactly what the worker changed and why.
func (s *Service) AppendWorkerAuditActivity(
	ctx context.Context,
	rootID, taskID, sessionKey, action, reason string,
) (*TaskActivity, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, errors.New("worker audit requires a task id")
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil, err
	}
	audit := &TaskActivity{
		ID:         newID("act"),
		TaskID:     taskID,
		RootID:     strings.TrimSpace(rootID),
		Type:       ActivityTypeSystemEvent,
		Author:     "system",
		Role:       "system",
		Body:       "[Worker 自管操作] " + strings.TrimSpace(action) + ": " + strings.TrimSpace(reason),
		SessionKey: strings.TrimSpace(sessionKey),
		CreatedAt:  time.Now().UTC(),
	}
	if err := NewActivityStore(store.db).Insert(ctx, audit); err != nil {
		return nil, err
	}
	return audit, nil
}
