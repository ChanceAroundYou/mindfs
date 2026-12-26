package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Router 事件账本的落库实现（Plan 2026-11-18，R1 T5）。
//
// 与 Router 决策台账（router_store.go）共用同一个 *sql.DB。表由
// migrateRouterEventTable 建：TaskStore 的启动迁移不在本任务允许改动的文件里，
// 所以这里在第一次使用时惰性建表（CREATE TABLE IF NOT EXISTS，可重复执行）。
//
// 生命周期：事件以 pending 落库 → ClaimEvent 做 CAS 领取 → 调用方执行副作用 →
// 副作用成功后才 CompleteEvent(done)。直接对 pending 行 complete 会报错，
// 避免「先推进游标后丢副作用」。

// ErrRouterEventNotFound 表示按 id 找不到事件行。
var ErrRouterEventNotFound = errors.New("router event not found")

const routerEventColumns = `id, root_id, task_id, run_id, kind, instance_key, unique_key,
user_activity_id, turn_id, parent_turn_id, chain_depth, source_decision_id, attempt, event_schema, category, subtype, parent_event_id, node_id, execution_segment, agent, model, trigger, purpose, summary, artifact_ref, payload_json, step_id, step_kind, step_seq, status,
claimed_by, claimed_at, completed_at, last_error, created_at, updated_at`

// migrateRouterEventTable 建事件账本表。可重复执行；旧库升级后表为空。
func migrateRouterEventTable(db *sql.DB) error {
	if db == nil {
		return errors.New("router event migration requires a database")
	}
	_, err := db.Exec(schemaRouterEventsDDL)
	if err != nil {
		return err
	}
	// Upgrade pre-envelope databases in place; SQLite lacks ADD COLUMN IF NOT EXISTS.
	cols := map[string]bool{}
	rows, err := db.Query(`PRAGMA table_info(router_events)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return err
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, col := range []string{"parent_turn_id", "event_schema", "category", "subtype", "parent_event_id", "node_id", "execution_segment", "agent", "model", "trigger", "purpose", "summary", "artifact_ref", "step_id", "step_kind"} {
		if !cols[col] {
			if _, err := db.Exec(`ALTER TABLE router_events ADD COLUMN ` + col + ` TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}
	if !cols["step_seq"] {
		if _, err := db.Exec(`ALTER TABLE router_events ADD COLUMN step_seq INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return nil
}

var (
	routerEventMigrateMu sync.Mutex
	routerEventMigrated  = map[*sql.DB]struct{}{}
)

// ensureRouterEventTable 每个连接只跑一次迁移；重开的库（新 *sql.DB）会再跑，
// CREATE TABLE IF NOT EXISTS 保证不报错也不改历史行。
func (s *RouterStore) ensureRouterEventTable() error {
	if s == nil || s.db == nil {
		return errors.New("router store requires a database")
	}
	routerEventMigrateMu.Lock()
	_, done := routerEventMigrated[s.db]
	routerEventMigrateMu.Unlock()
	if done {
		return nil
	}
	if err := migrateRouterEventTable(s.db); err != nil {
		return fmt.Errorf("migrate router events: %w", err)
	}
	routerEventMigrateMu.Lock()
	routerEventMigrated[s.db] = struct{}{}
	routerEventMigrateMu.Unlock()
	return nil
}

// InsertRouterEventTx writes one Router event using the caller-owned transaction.
// It does not migrate schema or commit/rollback the transaction.
func InsertRouterEventTx(ctx context.Context, tx *sql.Tx, ev RouterEvent) (RouterEvent, bool, error) {
	if tx == nil {
		return RouterEvent{}, false, errors.New("router event transaction required")
	}
	return insertRouterEvent(ctx, tx, ev)
}

// InsertEvent writes a durable Router event through the store's database.
func (s *RouterStore) InsertEvent(ctx context.Context, ev RouterEvent) (RouterEvent, bool, error) {
	if err := s.ensureRouterEventTable(); err != nil {
		return RouterEvent{}, false, err
	}
	return insertRouterEvent(ctx, s.db, ev)
}

func routerEventStorageKey(ev RouterEvent) string {
	uniqueKey := RouterEventUniqueKey(ev.TaskID, ev.RunID, ev.Kind, ev.InstanceKey)
	if ev.StepID != "" && ev.Kind != RouterEventGateWaiting {
		// 一个事件实例可产生多个显式 Step；Turn+Step 身份必须进入幂等键，
		// 否则后写的 Step 会被实例级唯一键静默吞掉。
		uniqueKey += "\x00" + ev.TurnID + "\x00" + ev.StepID
	}
	return uniqueKey
}

// Same-key rows are returned unchanged to preserve append-only event semantics.
func insertRouterEvent(ctx context.Context, exec interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, ev RouterEvent) (RouterEvent, bool, error) {
	ev.ID = strings.TrimSpace(ev.ID)
	if ev.ID == "" {
		ev.ID = newID("revt")
	}
	ev.RootID = strings.TrimSpace(ev.RootID)
	ev.TaskID = strings.TrimSpace(ev.TaskID)
	ev.RunID = strings.TrimSpace(ev.RunID)
	ev.InstanceKey = strings.TrimSpace(ev.InstanceKey)
	ev.TurnID = strings.TrimSpace(ev.TurnID)
	ev.ParentTurnID = strings.TrimSpace(ev.ParentTurnID)
	ev.UserActivityID = strings.TrimSpace(ev.UserActivityID)
	ev.SourceDecisionID = strings.TrimSpace(ev.SourceDecisionID)
	if ev.RootID == "" || ev.TaskID == "" {
		return RouterEvent{}, false, errors.New("router event requires root id and task id")
	}
	if !knownRouterEventKind(ev.Kind) {
		return RouterEvent{}, false, fmt.Errorf("unknown router event kind %q", ev.Kind)
	}
	// direct_stalled 描述的是没有 Run 的直连回合，completion_blocked 可能来自
	// 直连任务的证据门；其余 kind 一律必须有 Run，否则「哪个 Run 出了问题」
	// 在账本里就丢了。
	if ev.RunID == "" && !routerEventAllowsEmptyRun(ev.Kind) {
		return RouterEvent{}, false, fmt.Errorf("router event %s requires a run id", ev.Kind)
	}
	if ev.InstanceKey == "" {
		return RouterEvent{}, false, fmt.Errorf("router event %s requires an instance key", ev.Kind)
	}
	if ev.ChainDepth < 0 {
		return RouterEvent{}, false, fmt.Errorf("router event chain depth %d must be >= 0", ev.ChainDepth)
	}
	if ev.Attempt < 0 {
		return RouterEvent{}, false, fmt.Errorf("router event attempt %d must be >= 0", ev.Attempt)
	}
	if len(ev.PayloadJSON) > RouterEventMaxPayloadBytes {
		return RouterEvent{}, false, fmt.Errorf("router event payload %d bytes exceeds %d byte limit",
			len(ev.PayloadJSON), RouterEventMaxPayloadBytes)
	}
	if ev.PayloadJSON == "" {
		ev.PayloadJSON = "{}"
	}
	ev.StepID = strings.TrimSpace(ev.StepID)
	if ev.StepID == "" && (ev.StepKind != "" || ev.StepSeq != 0) {
		return RouterEvent{}, false, fmt.Errorf("router step fields without step id: kind=%q seq=%d", ev.StepKind, ev.StepSeq)
	}
	if ev.StepID != "" && !knownRouterStepKind(ev.StepKind) {
		return RouterEvent{}, false, fmt.Errorf("unknown router step kind %q for step %q", ev.StepKind, ev.StepID)
	}
	if ev.StepSeq < 0 {
		return RouterEvent{}, false, fmt.Errorf("router step seq must be non-negative, got %d", ev.StepSeq)
	}
	ev.Status = strings.TrimSpace(ev.Status)
	if ev.Status == "" {
		ev.Status = RouterEventPending
	}
	if !knownRouterEventStatus(ev.Status) {
		return RouterEvent{}, false, fmt.Errorf("unknown router event status %q", ev.Status)
	}
	now := time.Now().UTC()
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = now
	} else {
		ev.CreatedAt = ev.CreatedAt.UTC()
	}
	ev.UpdatedAt = ev.CreatedAt

	uniqueKey := routerEventStorageKey(ev)
	if ev.UniqueKey != "" && ev.UniqueKey != uniqueKey {
		return RouterEvent{}, false, fmt.Errorf("router event unique key %q does not match computed %q", ev.UniqueKey, uniqueKey)
	}
	ev.UniqueKey = uniqueKey

	res, err := exec.ExecContext(ctx, `
INSERT INTO router_events (`+routerEventColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(unique_key) DO NOTHING`,
		ev.ID, ev.RootID, ev.TaskID, ev.RunID, string(ev.Kind), ev.InstanceKey, ev.UniqueKey,
		ev.UserActivityID, ev.TurnID, ev.ParentTurnID, ev.ChainDepth, ev.SourceDecisionID, ev.Attempt,
		ev.EventSchema, ev.Category, ev.Subtype, ev.ParentEventID, ev.NodeID, ev.ExecutionSegment, ev.Agent, ev.Model, ev.Trigger, ev.Purpose, ev.Summary, ev.ArtifactRef,
		ev.PayloadJSON, ev.StepID, string(ev.StepKind), ev.StepSeq, ev.Status, ev.ClaimedBy, formatRouterTime(ev.ClaimedAt),
		formatRouterTime(ev.CompletedAt), ev.LastError,
		ev.CreatedAt.Format(routerTimeLayout), ev.UpdatedAt.Format(routerTimeLayout))
	if err != nil {
		return RouterEvent{}, false, err
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return RouterEvent{}, false, err
	}
	if inserted == 0 {
		if ev.Kind == RouterEventGateWaiting && ev.StepID != "" {
			// Upgrade the historical instance-key row in place so legacy waiting
			// evidence participates in Step projection without duplicating the ledger.
			_, err := exec.ExecContext(ctx, `
UPDATE router_events SET step_id = ?, step_kind = ?, step_seq = ?, updated_at = ?
WHERE unique_key = ? AND kind = ? AND step_id = ''`,
				ev.StepID, string(ev.StepKind), ev.StepSeq, ev.UpdatedAt.Format(routerTimeLayout),
				uniqueKey, string(RouterEventGateWaiting))
			if err != nil {
				return RouterEvent{}, false, err
			}
		}
		existing, err := routerEventByUniqueKey(ctx, exec, uniqueKey)
		if err != nil {
			return RouterEvent{}, false, err
		}
		return existing, false, nil
	}
	return ev, true, nil
}

func gateWaitingPayload(runflowNode RunflowNode) string {
	raw, err := json.Marshal(map[string]any{
		"node_id": runflowNode.NodeID, "node_run_id": runflowNode.ID, "execution_gen": runflowNode.ExecutionGen,
	})
	if err != nil {
		return "{}"
	}
	return string(raw)
}

func insertRouterGateDecisionStepTx(ctx context.Context, tx *sql.Tx, run *Runflow, runflowNode RunflowNode, decision, outputJSON, stamp string, now time.Time) error {
	if tx == nil || run == nil {
		return errors.New("workflow gate transaction and run required")
	}
	// gate_waiting 实例键用 execution_gen+1：首次等待（gen=0）与历史 attempt=1
	// 的键连续；就地重排（gen 递增）后再次等待是新实例。与扫描器同口径。
	seq := int(runflowNode.ExecutionGen) + 1
	instanceKey, err := RouterEventInstanceKey(RouterEventGateWaiting, run.ID, runflowNode.ID, seq, now)
	if err != nil {
		return err
	}
	waiting, err := routerEventByUniqueKey(ctx, tx, RouterEventUniqueKey(run.TaskID, run.ID, RouterEventGateWaiting, instanceKey))
	if errors.Is(err, ErrRouterEventNotFound) {
		var rootID string
		if err := tx.QueryRowContext(ctx, `SELECT root_id FROM tasks WHERE id=?`, run.TaskID).Scan(&rootID); err != nil {
			return err
		}
		waitingAt := runflowNode.StartedAt.UTC()
		if waitingAt.IsZero() || !waitingAt.Before(now) {
			waitingAt = now.UTC().Add(-time.Nanosecond)
		}
		stepID := instanceKey
		waiting, _, err = InsertRouterEventTx(ctx, tx, RouterEvent{
			RootID: rootID, TaskID: run.TaskID, RunID: run.ID, Kind: RouterEventGateWaiting,
			InstanceKey: instanceKey, TurnID: routerEventTurnID(run.ID, RouterEventGateWaiting, instanceKey),
			EventSchema: "router.v1", Category: "gate", Subtype: "waiting",
			NodeID: runflowNode.NodeID, Agent: runflowNode.Agent, Model: runflowNode.Model,
			Summary: "Human gate waiting", PayloadJSON: gateWaitingPayload(runflowNode),
			StepID: stepID, StepKind: RouterStepKindGate, StepSeq: seq, CreatedAt: waitingAt,
		})
	}
	if err != nil {
		return fmt.Errorf("load human gate waiting event: %w", err)
	}
	var rootID string
	if err := tx.QueryRowContext(ctx, `SELECT root_id FROM tasks WHERE id=?`, run.TaskID).Scan(&rootID); err != nil {
		return err
	}
	subtype := "approved"
	if decision == "reject" {
		subtype = "rejected"
	}
	payload, err := json.Marshal(map[string]any{"decision": decision, "output": json.RawMessage(outputJSON)})
	if err != nil {
		return err
	}
	ev := RouterEvent{
		RootID: rootID, TaskID: run.TaskID, RunID: run.ID, Kind: RouterEventGateDecided,
		InstanceKey: runflowNode.ID, TurnID: waiting.TurnID,
		EventSchema: waiting.EventSchema, Category: "gate", Subtype: subtype,
		ParentEventID: waiting.ID, NodeID: runflowNode.NodeID, ExecutionSegment: waiting.ExecutionSegment,
		Agent: waiting.Agent, Model: waiting.Model, Trigger: waiting.Trigger,
		Purpose: waiting.Purpose, Summary: "Human gate " + subtype, PayloadJSON: string(payload),
		StepID: waiting.StepID, StepKind: RouterStepKindGate, StepSeq: waiting.StepSeq,
		CreatedAt: now.UTC(),
	}
	_, _, err = InsertRouterEventTx(ctx, tx, ev)
	return err
}

func routerEventByUniqueKey(ctx context.Context, query interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, uniqueKey string) (RouterEvent, error) {
	row := query.QueryRowContext(ctx, `SELECT `+routerEventColumns+` FROM router_events WHERE unique_key = ? LIMIT 1`, uniqueKey)
	return scanRouterEvent(row)
}

func (s *RouterStore) eventByUniqueKey(ctx context.Context, uniqueKey string) (RouterEvent, error) {
	return routerEventByUniqueKey(ctx, s.db, uniqueKey)
}

func (s *RouterStore) eventByID(ctx context.Context, eventID string) (RouterEvent, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+routerEventColumns+` FROM router_events WHERE id = ? LIMIT 1`, eventID)
	return scanRouterEvent(row)
}

func (s *RouterStore) eventStatus(ctx context.Context, eventID string) (string, error) {
	var status string
	err := s.db.QueryRowContext(ctx, `SELECT status FROM router_events WHERE id = ? LIMIT 1`, eventID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrRouterEventNotFound
	}
	if err != nil {
		return "", err
	}
	return status, nil
}

func scanRouterEvents(rows *sql.Rows) ([]RouterEvent, error) {
	events := make([]RouterEvent, 0)
	for rows.Next() {
		ev, err := scanRouterEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, ev)
	}
	return events, rows.Err()
}

func scanRouterEvent(row scanner) (RouterEvent, error) {
	var (
		ev                     RouterEvent
		kind, stepKind         string
		claimedAt, completedAt string
		createdRaw, updatedRaw string
	)
	if err := row.Scan(&ev.ID, &ev.RootID, &ev.TaskID, &ev.RunID, &kind, &ev.InstanceKey,
		&ev.UniqueKey, &ev.UserActivityID, &ev.TurnID, &ev.ParentTurnID, &ev.ChainDepth, &ev.SourceDecisionID,
		&ev.Attempt, &ev.EventSchema, &ev.Category, &ev.Subtype, &ev.ParentEventID, &ev.NodeID, &ev.ExecutionSegment, &ev.Agent, &ev.Model, &ev.Trigger, &ev.Purpose, &ev.Summary, &ev.ArtifactRef, &ev.PayloadJSON, &ev.StepID, &stepKind, &ev.StepSeq, &ev.Status, &ev.ClaimedBy, &claimedAt, &completedAt,
		&ev.LastError, &createdRaw, &updatedRaw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RouterEvent{}, ErrRouterEventNotFound
		}
		return RouterEvent{}, err
	}
	ev.Kind = RouterEventKind(kind)
	ev.StepKind = RouterStepKind(stepKind)
	// 旧行可能没有信封字段；按 Kind 补兼容默认值，不回写磁盘。
	if ev.EventSchema == "" {
		ev.EventSchema = routerEventEnvelopeSchema
	}
	if ev.Category == "" {
		ev.Category = routerEventEnvelopeCategory
	}
	if ev.Subtype == "" {
		ev.Subtype = string(ev.Kind)
	}
	ev.ClaimedAt = parseRouterTime(claimedAt)
	ev.CompletedAt = parseRouterTime(completedAt)
	ev.CreatedAt = parseRouterTime(createdRaw)
	ev.UpdatedAt = parseRouterTime(updatedRaw)
	return ev, nil
}

// routerSettleCompensationTurnPrefix 标记「已经做过一次结算补偿」的事件回合。
// 它同时是补偿闸：带这个前缀的 turn_id 不会再被重排，所以同一个失败事件最多
// 补一次，补偿再失败也不会每拍重烧模型预算。
const routerSettleCompensationTurnPrefix = "c:"

// ListFailedSettleEvents 返回 since 之后落 failed、还没有补偿过的结算事件。
//
// 只取 run_settled：其它事件（失败/停滞/审批）的说明是进度汇报，丢了不影响
// 「任务成功跑完要有总结」这条契约，而结算事件丢了会让用户看不到这一轮的结果。
func (s *RouterStore) ListFailedSettleEvents(ctx context.Context, since time.Time, limit int) ([]RouterEvent, error) {
	if err := s.ensureRouterEventTable(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 5
	}
	// 与 PruneEvents 同一口径：created_at 的小数位长度不定，截到整秒再比。
	cut := since.UTC().Format(routerCoordinateSQLTimeLayout)
	rows, err := s.db.QueryContext(ctx, `SELECT `+routerEventColumns+`
FROM router_events
WHERE status = ? AND kind = ? AND substr(turn_id, 1, 2) <> ? AND substr(created_at, 1, 19) >= ? AND `+routerRootScope+`
ORDER BY created_at ASC, id ASC LIMIT ?`,
		RouterEventFailed, RouterEventRunSettled, routerSettleCompensationTurnPrefix, cut, s.routingRoot, s.routingRoot, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanRouterEvents(rows)
}

// RequeueFailedEventForCompensation 把已经落 failed 的结算事件重新放回队列。
//
// 与 RetryEvent 的区别：RetryEvent 服务同一回合内的瞬时失败（attempt+1，受
// routerEventTurnMaxAttempts 约束）；这里面对的是几小时前就失败、重试预算早已
// 用尽的事件，所以 attempt 归零重新计，turn_id 换成补偿专用键 —— 否则会命中旧
// 回合 (task_id, turn_id) 的幂等行，模型根本不会再被调用一次。
//
// 返回 false 表示事件不在 failed 状态或已经补偿过，调用方不得再动它。
func (s *RouterStore) RequeueFailedEventForCompensation(ctx context.Context, eventID, reason string) (bool, error) {
	if err := s.ensureRouterEventTable(); err != nil {
		return false, err
	}
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return false, errors.New("router event id required")
	}
	now := time.Now().UTC().Format(routerTimeLayout)
	res, err := s.db.ExecContext(ctx, `
UPDATE router_events
SET status = ?, attempt = 0, turn_id = ? || turn_id, claimed_by = '', claimed_at = '',
    completed_at = '', last_error = ?, updated_at = ?
WHERE id = ? AND status = ? AND turn_id <> '' AND substr(turn_id, 1, 2) <> ? AND `+routerRootScope,
		RouterEventPending, routerSettleCompensationTurnPrefix, reason, now,
		eventID, RouterEventFailed, routerSettleCompensationTurnPrefix, s.routingRoot, s.routingRoot)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// RecoverFailedSettleEvent 把失败的 run_settled 事件重新放回队列，并在重开后
// 仍沿用原事件号（动作号）。turn_id 的补偿专用前缀只用于绕过旧回合幂等键；
// 已经补偿过的事件返回 requeued=false，调用方不得再烧一次模型调用。
func (s *RouterStore) RecoverFailedSettleEvent(ctx context.Context, eventID, reason string) (RouterEvent, bool, error) {
	if err := s.ensureRouterEventTable(); err != nil {
		return RouterEvent{}, false, err
	}
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return RouterEvent{}, false, errors.New("router event id required")
	}
	before, err := s.eventByID(ctx, eventID)
	if err != nil {
		return RouterEvent{}, false, err
	}
	if before.Kind != RouterEventRunSettled {
		return before, false, fmt.Errorf("router event %s kind %s is not run_settled", eventID, before.Kind)
	}
	requeued, err := s.RequeueFailedEventForCompensation(ctx, eventID, reason)
	if err != nil {
		return before, false, err
	}
	after, err := s.eventByID(ctx, eventID)
	if err != nil {
		return before, requeued, err
	}
	return after, requeued, nil
}
