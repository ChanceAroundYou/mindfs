package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// RecordRouterToolStep records a Tool Step using the provider's stable call ID.
func (s *Service) RecordRouterToolStep(ctx context.Context, rootID, sessionKey, turnID, callID string, seq int, summary string) error {
	return s.recordRouterActivityStep(ctx, rootID, sessionKey, turnID, "tool:"+strings.TrimSpace(callID), RouterStepKindTool, seq, summary)
}

func (s *Service) RecordRouterFileStep(ctx context.Context, rootID, sessionKey, turnID, path string, seq int, summary string) error {
	return s.recordRouterActivityStep(ctx, rootID, sessionKey, turnID, "file:"+strings.TrimSpace(path), RouterStepKindFile, seq, summary)
}

func (s *Service) recordRouterActivityStep(ctx context.Context, rootID, sessionKey, turnID, stepID string, kind RouterStepKind, seq int, summary string) error {
	return s.recordRouterActivityStepForRun(ctx, rootID, sessionKey, turnID, stepID, kind, seq, summary, "")
}

func (s *Service) recordRouterActivityStepForRun(ctx context.Context, rootID, sessionKey, turnID, stepID string, kind RouterStepKind, seq int, summary, explicitRunID string) error {
	if s == nil || strings.TrimSpace(rootID) == "" || strings.TrimSpace(sessionKey) == "" || strings.TrimSpace(turnID) == "" || strings.TrimSpace(stepID) == "" {
		return errors.New("router activity Step identity required")
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return err
	}
	taskID, err := store.TaskIDForSession(ctx, sessionKey)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
	if taskID == "" {
		return nil
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
	if strings.TrimSpace(task.ArchivedAt) != "" || isTerminalStatus(task.Status) {
		return nil
	}
	run, err := store.RunflowForTask(ctx, taskID)
	if explicitRunID != "" {
		run, err = store.RunflowByID(ctx, explicitRunID)
		if err == nil && run != nil && run.TaskID != taskID {
			return errors.New("replay run does not own session task")
		}
	}
	if err != nil {
		if errors.Is(err, ErrRunflowNotFound) || errors.Is(err, sql.ErrNoRows) || errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
	if run == nil {
		return nil
	}
	var node *RunflowNode
	if explicitRunID != "" {
		if runflowNode, nodeErr := store.RunflowNodeBySessionKeyForRun(ctx, run.ID, sessionKey); nodeErr == nil {
			node = &runflowNode
		} else if !errors.Is(nodeErr, ErrRunflowNodeNotFound) && !errors.Is(nodeErr, sql.ErrNoRows) {
			if errors.Is(nodeErr, context.Canceled) {
				return nil
			}
			return nodeErr
		}
	} else if runflowNode, nodeErr := store.RunflowNodeBySessionKey(ctx, taskID, sessionKey); nodeErr == nil {
		node = &runflowNode
	} else if !errors.Is(nodeErr, ErrRunflowNodeNotFound) && !errors.Is(nodeErr, sql.ErrNoRows) {
		if errors.Is(nodeErr, context.Canceled) {
			return nil
		}
		return nodeErr
	}
	if explicitRunID == "" && node == nil && !routerActivitySessionAcceptsSteps(task, run, sessionKey) {
		return nil
	}
	raw, err := json.Marshal(map[string]string{"session_key": sessionKey, "identity": stepID})
	if err != nil {
		return err
	}
	ev := RouterEvent{RootID: rootID, TaskID: taskID, RunID: run.ID, Kind: RouterEventStepObserved, InstanceKey: stepID, TurnID: turnID, Summary: summary, PayloadJSON: string(raw), StepID: stepID, StepKind: kind, StepSeq: seq, CreatedAt: time.Now().UTC()}
	applyRouterEventEnvelope(&ev, ev.Kind, node)
	_, _, err = NewRouterStore(store.db).InsertEvent(ctx, ev)
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// routerActivitySessionAcceptsSteps 判断找不到活跃 RunflowNode 的 Session 是否仍是
// 在执行中的 Run 共享会话。task.MainSessionKey 会在缺省时回填最近的
// Activity/Run/RunflowNode 会话，不能用来判断会话是否仍打开。已关闭的旧节点会话
// 与旧 Run 会话继续上报时不再产生 step_observed。
func routerActivitySessionAcceptsSteps(task Task, run *Runflow, sessionKey string) bool {
	if task.Status != StatusRunning || run == nil {
		return false
	}
	return strings.TrimSpace(run.SessionKey) == strings.TrimSpace(sessionKey) &&
		ProjectStatusFromRun(run) == StatusRunning
}

func (s *Service) insertRouterEventForRunWithStep(ctx context.Context, store *TaskStore, task Task, run *Runflow, origin routerEventOrigin, kind RouterEventKind, instanceKey string, attempt int, extra map[string]any, turnID string, now time.Time, stepID string, stepKind RouterStepKind, stepSeq int, node ...*RunflowNode) (RouterEvent, bool, error) {
	payload := s.routerEventPayload(ctx, run)
	for key, value := range extra {
		payload[key] = value
	}
	// S0 主动监管：失败/停摆事件额外带一份水位观测（模式、open/failed 节点、预算余额）。
	// off 时完全不改 payload，与既有事件逐字节一致。
	if kind == RouterEventRunFailed || kind == RouterEventRunStalled {
		if _, exists := payload["supervision"]; !exists {
			if obs := s.supervisionObservation(ctx, store, task, run, now); obs != nil {
				payload["supervision"] = obs
			}
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return RouterEvent{}, false, fmt.Errorf("marshal router event %s payload: %w", kind, err)
	}
	if len(raw) > RouterEventMaxPayloadBytes {
		return RouterEvent{}, false, fmt.Errorf("router event %s payload %d bytes exceeds %d", kind, len(raw), RouterEventMaxPayloadBytes)
	}
	if strings.TrimSpace(turnID) == "" {
		turnID = routerEventTurnID(run.ID, kind, instanceKey)
	}
	ev := RouterEvent{
		RootID:           strings.TrimSpace(task.RootID),
		TaskID:           run.TaskID,
		RunID:            run.ID,
		Kind:             kind,
		InstanceKey:      instanceKey,
		UserActivityID:   origin.userActivityID,
		TurnID:           turnID,
		ChainDepth:       s.routerEventChainDepth(ctx, store, origin.userActivityID),
		SourceDecisionID: origin.decisionID,
		Attempt:          attempt,
		PayloadJSON:      string(raw),
		CreatedAt:        now.UTC(),
		StepID:           stepID,
		StepKind:         stepKind,
		StepSeq:          stepSeq,
	}
	var runflowNode *RunflowNode
	if len(node) > 0 {
		runflowNode = node[0]
	}
	applyRouterEventEnvelope(&ev, kind, runflowNode)
	return NewRouterStore(store.db).InsertEvent(ctx, ev)
}

// emitRouterEvent 是生命周期钩子的薄封装：判定该 Run 是否 Router-owned，
// 不满足就静默返回（不报错、不写事件）。结算窗口内的钩子也走它，保证与扫描
// 完全同一套判据。
func (s *Service) emitRouterEvent(ctx context.Context, store *TaskStore, runID string, kind RouterEventKind, instanceKey, userActivityID, turnID, sourceDecisionID string, payload any) error {
	if s == nil || store == nil {
		return errors.New("kanban service and task store required")
	}
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return errors.New("router event run id required")
	}
	if !knownRouterEventKind(kind) {
		return fmt.Errorf("unknown router event kind %q", kind)
	}
	run, err := store.RunflowByID(ctx, runID)
	if err != nil {
		return err
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(task.ArchivedAt) != "" {
		return nil
	}
	origin, err := s.routerEventOriginForRun(ctx, store, run)
	if err != nil {
		return err
	}
	if !origin.owned {
		return nil
	}
	if value := strings.TrimSpace(userActivityID); value != "" {
		origin.userActivityID = value
	}
	if value := strings.TrimSpace(sourceDecisionID); value != "" {
		origin.decisionID = value
	}
	extra := map[string]any{}
	if payload != nil {
		fields, ok := payload.(map[string]any)
		if !ok {
			return fmt.Errorf("router event %s payload must be a map", kind)
		}
		extra = fields
	}
	now := time.Now().UTC()
	instanceKey = strings.TrimSpace(instanceKey)
	wave, failedNode, err := routerEventInstanceWave(ctx, store, run.ID, kind, nil)
	if err != nil {
		return err
	}
	if instanceKey == "" {
		instanceKey, err = RouterEventInstanceKey(kind, run.ID, "", wave, now)
		if err == nil && kind == RouterEventRunSettled {
			instanceKey, err = routerSettlementInstance(ctx, store, run, nil)
		}
		if err != nil {
			return err
		}
	}
	_, _, err = s.insertRouterEventForRun(ctx, store, task, run, origin, kind, instanceKey, 0, extra, turnID, now, failedNode)
	return err
}

// emitRunTerminalRouterEvent 把 Run 的终态翻译成 settled/failed；cancelled 不产
// 事件（取消是操作员决定）。判据与扫描共用 routerEventTerminalKind，避免「终态
// 来自任务行」的两条路径给出不同结论。
func (s *Service) emitRunTerminalRouterEvent(ctx context.Context, store *TaskStore, run *Runflow) {
	if s == nil || store == nil || run == nil {
		return
	}
	task, err := store.GetTask(ctx, run.TaskID)
	if err != nil {
		return
	}
	kind := s.routerEventTerminalKind(ctx, store, task, run)
	if kind == "" {
		return
	}
	if err := s.emitRouterEvent(ctx, store, run.ID, kind, "", "", "", "", nil); err != nil {
		log.Printf("[kanban/router-events] terminal hook run=%s kind=%s err=%v", run.ID, kind, err)
	}
}

// emitOperatorOutcomeRouterEvent 是操作员 Complete/Fail 的钩子：这条路径不重写
// Run 投影，按操作员给出的任务事件决定类型（任务状态已无 fail —— Fail 落
// cancelled，「这一轮失败」的信息由事件类型携带）。写事件失败只记日志，不回滚决定。
func (s *Service) emitOperatorOutcomeRouterEvent(ctx context.Context, store *TaskStore, runID, taskEvent string) {
	kind := RouterEventKind("")
	switch taskEvent {
	case "completed":
		kind = RouterEventRunSettled
	case "task_failed":
		kind = RouterEventRunFailed
	default:
		return
	}
	if err := s.emitRouterEvent(ctx, store, runID, kind, "", "", "", "", nil); err != nil {
		log.Printf("[kanban/router-events] operator hook run=%s event=%s err=%v", runID, taskEvent, err)
	}
}
