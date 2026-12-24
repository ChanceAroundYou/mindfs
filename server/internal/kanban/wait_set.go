package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// WaitSet 是 4a 的高层入口：登记先持久化等待再查快照并补读窗口；观察源按
// SourceKind 路由到内置 inbox_receipt / delivery_receipt 适配器或 4b 注册的
// ProjectWaitObserver。短等只等待结果，不取消持久等待。
type WaitSet struct {
	store        *ProjectWaitStore
	inbox        *ProjectInboxStore
	delivery     *ProjectDeliveryStore
	observers    map[ProjectWaitSourceKind]ProjectWaitObserver
	sleep        func(context.Context, time.Duration) error
	pollInterval time.Duration
}

func NewWaitSet(store *ProjectWaitStore) *WaitSet {
	return &WaitSet{
		store:        store,
		observers:    map[ProjectWaitSourceKind]ProjectWaitObserver{},
		pollInterval: 5 * time.Millisecond,
	}
}

func (s *TaskStore) WaitSet() *WaitSet {
	ws := NewWaitSet(s.ProjectWait())
	ws.SetInboxStore(s.ProjectInbox())
	return ws
}

func (ws *WaitSet) SetInboxStore(inbox *ProjectInboxStore) {
	if ws != nil {
		ws.inbox = inbox
	}
}

func (ws *WaitSet) SetDeliveryStore(delivery *ProjectDeliveryStore) {
	if ws != nil {
		ws.delivery = delivery
	}
}

// RegisterObserver 为自定义观察源注册快照与窗口补读适配器；传 nil 清除。
func (ws *WaitSet) RegisterObserver(kind ProjectWaitSourceKind, observer ProjectWaitObserver) {
	if ws == nil {
		return
	}
	if ws.observers == nil {
		ws.observers = map[ProjectWaitSourceKind]ProjectWaitObserver{}
	}
	kind = ProjectWaitSourceKind(strings.TrimSpace(string(kind)))
	if observer == nil {
		delete(ws.observers, kind)
		return
	}
	ws.observers[kind] = observer
}

func (ws *WaitSet) observerFor(kind ProjectWaitSourceKind) ProjectWaitObserver {
	if ws == nil {
		return nil
	}
	if obs, ok := ws.observers[kind]; ok && obs != nil {
		return obs
	}
	switch kind {
	case ProjectWaitSourceInboxReceipt:
		if ws.inbox != nil {
			return projectWaitInboxObserver{inbox: ws.inbox}
		}
	case ProjectWaitSourceDeliveryReceipt:
		if ws.delivery != nil {
			return projectWaitDeliveryObserver{delivery: ws.delivery}
		}
	}
	return nil
}

// RegisterWait 先在一个事务里持久化等待与条件，提交后再查当前快照并补读登记
// 窗口。条件命中、游标与待投递引用由 ApplyObservation 在同一事务处理。
func (ws *WaitSet) RegisterWait(ctx context.Context, reg ProjectWaitRegistration) (ProjectWait, bool, error) {
	if ws == nil || ws.store == nil {
		return ProjectWait{}, false, projectWaitInvalid("wait set not initialized")
	}
	if err := ws.store.ensure(); err != nil {
		return ProjectWait{}, false, err
	}
	reg, err := reg.normalized()
	if err != nil {
		return ProjectWait{}, false, err
	}
	if reg.WaitID == "" {
		reg.WaitID, err = newProjectWaitID()
		if err != nil {
			return ProjectWait{}, false, err
		}
	}
	tx, err := ws.store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectWait{}, false, fmt.Errorf("project wait: begin register: %w", err)
	}
	defer tx.Rollback()
	created, err := ws.store.insertWaitTx(ctx, tx, reg, ws.store.clockNow())
	if err != nil {
		return ProjectWait{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return ProjectWait{}, false, fmt.Errorf("project wait: commit register: %w", err)
	}
	wait, err := ws.store.GetWait(ctx, reg.WaitID)
	if err != nil {
		return ProjectWait{}, created, err
	}
	if created || wait.Status == ProjectWaitStatusWaiting {
		wait, err = ws.reconcileRegistration(ctx, wait)
		if err != nil {
			return wait, created, err
		}
	}
	return wait, created, nil
}

// reconcileRegistration 在等待已落库后查询当前快照，再按条件补读登记窗口。
// 快照/补读事件仍走同一 ApplyObservation 去重与结算路径。
func (ws *WaitSet) reconcileRegistration(ctx context.Context, wait ProjectWait) (ProjectWait, error) {
	conditions := append([]ProjectWaitCondition(nil), wait.Conditions...)
	for _, cond := range conditions {
		if wait.Status != ProjectWaitStatusWaiting {
			break
		}
		observer := ws.observerFor(cond.SourceKind)
		if observer == nil {
			continue
		}
		snapshot, found, err := observer.SnapshotWait(ctx, cond)
		if err != nil {
			return wait, fmt.Errorf("project wait: snapshot %s/%s: %w", cond.ConditionID, cond.SourceID, err)
		}
		if found {
			wait, err = ws.applyForCondition(ctx, wait, cond, snapshot)
			if err != nil {
				return wait, err
			}
		}
		if wait.Status != ProjectWaitStatusWaiting {
			break
		}
		events, err := observer.BackfillWait(ctx, cond)
		if err != nil {
			return wait, fmt.Errorf("project wait: backfill %s/%s: %w", cond.ConditionID, cond.SourceID, err)
		}
		for _, event := range events {
			wait, err = ws.applyForCondition(ctx, wait, cond, event)
			if err != nil {
				return wait, err
			}
			if wait.Status != ProjectWaitStatusWaiting {
				break
			}
		}
	}
	return ws.store.GetWait(ctx, wait.WaitID)
}

func (ws *WaitSet) applyForCondition(
	ctx context.Context,
	wait ProjectWait,
	cond ProjectWaitCondition,
	obs ProjectWaitObservation,
) (ProjectWait, error) {
	if obs.SourceKind == "" {
		obs.SourceKind = cond.SourceKind
	}
	if obs.SourceID == "" {
		obs.SourceID = cond.SourceID
	}
	if obs.RunID == "" {
		obs.RunID = cond.RunID
	}
	updated, _, err := ws.store.ApplyObservation(ctx, wait.WaitID, cond.ConditionID, obs)
	if err != nil {
		return wait, err
	}
	return updated, nil
}

// ObserveSource 把一次外部观察送入指定条件；去重、游标与结算在存储事务内完成。
func (ws *WaitSet) ObserveSource(
	ctx context.Context,
	waitID, conditionID string,
	obs ProjectWaitObservation,
) (ProjectWait, bool, error) {
	if ws == nil || ws.store == nil {
		return ProjectWait{}, false, projectWaitInvalid("wait set not initialized")
	}
	return ws.store.ApplyObservation(ctx, waitID, conditionID, obs)
}

// ObserveInboxReceipt 复用 3a ProjectInboxStore.GetReceipt 回读收据并送入等待。
func (ws *WaitSet) ObserveInboxReceipt(ctx context.Context, waitID, conditionID, requestID string) (ProjectWait, bool, error) {
	if ws == nil || ws.store == nil {
		return ProjectWait{}, false, projectWaitInvalid("wait set not initialized")
	}
	if ws.inbox == nil {
		return ProjectWait{}, false, projectWaitInvalid("inbox store not configured")
	}
	receipt, err := ws.inbox.GetReceipt(ctx, requestID)
	if err != nil {
		return ProjectWait{}, false, err
	}
	return ws.store.ApplyObservation(ctx, waitID, conditionID, projectWaitObservationFromInboxReceipt(receipt))
}

// ObserveDeliveryReceipt 复用 3a ProjectDeliveryStore.GetRecord（含本地保存的
// 接收收据）送入等待。
func (ws *WaitSet) ObserveDeliveryReceipt(ctx context.Context, waitID, conditionID, requestID string) (ProjectWait, bool, error) {
	if ws == nil || ws.store == nil {
		return ProjectWait{}, false, projectWaitInvalid("wait set not initialized")
	}
	if ws.delivery == nil {
		return ProjectWait{}, false, projectWaitInvalid("delivery store not configured")
	}
	record, err := ws.delivery.GetRecord(ctx, requestID)
	if err != nil {
		return ProjectWait{}, false, err
	}
	return ws.store.ApplyObservation(ctx, waitID, conditionID, projectWaitObservationFromDeliveryRecord(record))
}

// ShortWait 等待到结算或超时返回当前持久状态；超时或退出不会取消持久等待。
// 默认每次轮询 sleep，测试可注入假睡眠推进假时钟。
func (ws *WaitSet) ShortWait(ctx context.Context, waitID string, timeout time.Duration) (ProjectWait, bool, error) {
	if ws == nil || ws.store == nil {
		return ProjectWait{}, false, projectWaitInvalid("wait set not initialized")
	}
	waitID = strings.TrimSpace(waitID)
	if waitID == "" {
		return ProjectWait{}, false, projectWaitInvalid("wait id required")
	}
	deadline := ws.store.clockNow().Add(timeout)
	for {
		wait, err := ws.store.GetWait(ctx, waitID)
		if err != nil {
			return ProjectWait{}, false, err
		}
		switch wait.Status {
		case ProjectWaitStatusSatisfied, ProjectWaitStatusException:
			return wait, true, nil
		case ProjectWaitStatusCancelled:
			return wait, false, nil
		}
		now := ws.store.clockNow()
		if timeout <= 0 || !now.Before(deadline) {
			return wait, false, nil
		}
		if err := ctx.Err(); err != nil {
			return wait, false, err
		}
		delay := ws.pollInterval
		if delay <= 0 {
			delay = 5 * time.Millisecond
		}
		if remaining := deadline.Sub(now); remaining < delay {
			delay = remaining
		}
		sleep := ws.sleep
		if sleep == nil {
			sleep = defaultWaitSetSleep
		}
		if err := sleep(ctx, delay); err != nil {
			return wait, false, err
		}
	}
}

func defaultWaitSetSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		d = time.Millisecond
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type projectWaitInboxObserver struct {
	inbox *ProjectInboxStore
}

func (o projectWaitInboxObserver) SnapshotWait(ctx context.Context, cond ProjectWaitCondition) (ProjectWaitObservation, bool, error) {
	if o.inbox == nil {
		return ProjectWaitObservation{}, false, errors.New("project wait: inbox store required")
	}
	receipt, err := o.inbox.GetReceipt(ctx, cond.SourceID)
	if errors.Is(err, ErrProjectInboxNotFound) {
		return ProjectWaitObservation{}, false, nil
	}
	if err != nil {
		return ProjectWaitObservation{}, false, err
	}
	return projectWaitObservationFromInboxReceipt(receipt), true, nil
}

// BackfillWait 对单条收件索引没有额外窗口事件：GetReceipt 已返回当前最新状态。
func (o projectWaitInboxObserver) BackfillWait(context.Context, ProjectWaitCondition) ([]ProjectWaitObservation, error) {
	return nil, nil
}

type projectWaitDeliveryObserver struct {
	delivery *ProjectDeliveryStore
}

func (o projectWaitDeliveryObserver) SnapshotWait(ctx context.Context, cond ProjectWaitCondition) (ProjectWaitObservation, bool, error) {
	if o.delivery == nil {
		return ProjectWaitObservation{}, false, errors.New("project wait: delivery store required")
	}
	record, err := o.delivery.GetRecord(ctx, cond.SourceID)
	if errors.Is(err, ErrProjectInboxNotFound) {
		return ProjectWaitObservation{}, false, nil
	}
	if err != nil {
		return ProjectWaitObservation{}, false, err
	}
	return projectWaitObservationFromDeliveryRecord(record), true, nil
}

// BackfillWait 投递记录保存了最新接收收据；当前状态已覆盖登记窗口。
func (o projectWaitDeliveryObserver) BackfillWait(context.Context, ProjectWaitCondition) ([]ProjectWaitObservation, error) {
	return nil, nil
}

func projectWaitObservationFromInboxReceipt(receipt ProjectInboxReceipt) ProjectWaitObservation {
	status := ProjectWaitObservationPending
	reason := ""
	switch receipt.State {
	case ProjectInboxProcessed:
		status = ProjectWaitObservationSatisfied
		reason = strings.TrimSpace(receipt.ProcessEvidence)
	case ProjectInboxRevoked:
		status = ProjectWaitObservationException
		reason = strings.TrimSpace(receipt.RevokeReason)
		if reason == "" {
			reason = "inbox receipt revoked"
		}
	case ProjectInboxConsumed:
		reason = "inbox receipt consumed in turn " + receipt.TurnID
	case ProjectInboxReceived:
		reason = "inbox receipt received"
	default:
		status = ProjectWaitObservationException
		reason = "unknown inbox receipt state " + string(receipt.State)
	}
	evidence, _ := json.Marshal(map[string]any{
		"request_id":       receipt.RequestID,
		"state":            receipt.State,
		"turn_id":          receipt.TurnID,
		"process_evidence": receipt.ProcessEvidence,
		"revoke_reason":    receipt.RevokeReason,
	})
	return ProjectWaitObservation{
		SourceKind:    ProjectWaitSourceInboxReceipt,
		SourceID:      receipt.RequestID,
		ChangeVersion: projectWaitInboxReceiptVersion(receipt),
		Status:        status,
		Reason:        reason,
		EvidenceJSON:  string(evidence),
	}
}

func projectWaitInboxReceiptVersion(receipt ProjectInboxReceipt) string {
	stamp := receipt.ReceivedAt
	detail := ""
	switch receipt.State {
	case ProjectInboxConsumed:
		stamp = receipt.ConsumedAt
		detail = receipt.TurnID
	case ProjectInboxProcessed:
		stamp = receipt.ProcessedAt
		detail = receipt.TurnID + ":" + receipt.ProcessEvidence
	case ProjectInboxRevoked:
		stamp = receipt.RevokedAt
		detail = receipt.RevokeReason
	default:
		detail = receipt.TurnID
	}
	return "inbox:" + string(receipt.State) + ":" + formatProjectWaitTime(stamp) + ":" + detail
}

func projectWaitObservationFromDeliveryRecord(record ProjectDeliveryRecord) ProjectWaitObservation {
	status := ProjectWaitObservationPending
	reason := ""
	switch record.State {
	case ProjectDeliveryDelivered:
		switch record.Receipt.State {
		case ProjectInboxProcessed:
			status = ProjectWaitObservationSatisfied
			reason = strings.TrimSpace(record.Receipt.ProcessEvidence)
		case ProjectInboxRevoked:
			status = ProjectWaitObservationException
			reason = strings.TrimSpace(record.Receipt.RevokeReason)
			if reason == "" {
				reason = "delivery receipt revoked"
			}
		case ProjectInboxConsumed:
			reason = "delivery receipt consumed in turn " + record.Receipt.TurnID
		case ProjectInboxReceived:
			reason = "delivery receipt received"
		default:
			reason = "delivery delivered, receipt pending"
		}
	case ProjectDeliveryUnknown:
		reason = strings.TrimSpace(record.LastError)
		if reason == "" {
			reason = "delivery outcome unknown"
		}
	case ProjectDeliveryPending:
		reason = "delivery pending"
	default:
		status = ProjectWaitObservationException
		reason = "unknown delivery state " + string(record.State)
	}
	version := "delivery:" + string(record.State) + ":" + formatProjectWaitTime(record.UpdatedAt) +
		fmt.Sprintf(":%d", record.Attempts)
	if record.Receipt.RequestID != "" || record.Receipt.State != "" {
		version += ":" + projectWaitInboxReceiptVersion(record.Receipt)
	}
	evidence, _ := json.Marshal(map[string]any{
		"request_id":      record.RequestID,
		"delivery_state":  record.State,
		"attempts":        record.Attempts,
		"receipt_state":   record.Receipt.State,
		"receipt_turn_id": record.Receipt.TurnID,
		"last_error":      record.LastError,
	})
	return ProjectWaitObservation{
		SourceKind:    ProjectWaitSourceDeliveryReceipt,
		SourceID:      record.RequestID,
		ChangeVersion: version,
		Status:        status,
		Reason:        reason,
		EvidenceJSON:  string(evidence),
	}
}
