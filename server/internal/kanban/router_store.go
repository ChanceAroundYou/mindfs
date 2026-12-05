package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Router 台账（Plan 2026-11-14 §17）。四张表在所有节点都存在，但只有
// mode != off 的节点会写入。P0 只写 router_decisions（shadow）；router_sessions
// 从 P1 开始使用，router_task_state 从 P1 开始使用；router_launch_effects
// 记录运行期动作的外部启动，避免 applied_seq 回退后重复启动 Agent/Run。

const routerTimeLayout = time.RFC3339Nano

// migrateRouterTables 建 Router 三张表。可重复执行；旧库升级后三表为空，
// 行为与改造前完全一致。
func migrateRouterTables(db *sql.DB) error {
	_, err := db.Exec(schemaRouterTablesDDL)
	if err != nil {
		return err
	}
	// 旧库逐列补齐（同名幂等）。out_of_band 三个列记录「用户在会话视图里自己
	// 推的一轮」：这个标记原先只在进程内 map 里，重启就丢，任务永远停在
	// running（C2，见 service_recover_out_of_band.go）。
	for _, stmt := range []string{
		`ALTER TABLE router_task_state ADD COLUMN out_of_band INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE router_task_state ADD COLUMN out_of_band_started_at TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE router_task_state ADD COLUMN out_of_band_session_key TEXT NOT NULL DEFAULT ''`,
		// had_tool_calls 记「这一轮会话有没有真实执行结果」：结算总结只在这条为真
		// 时才把最后一条 say 升成任务结论，否则每轮闲聊都会顶掉卡片摘要。
		`ALTER TABLE router_decisions ADD COLUMN had_tool_calls INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, alterErr := db.Exec(stmt); alterErr != nil && !strings.Contains(strings.ToLower(alterErr.Error()), "duplicate column name") {
			return alterErr
		}
	}
	return nil
}

type RouterStore struct {
	db *sql.DB
}

func NewRouterStore(db *sql.DB) *RouterStore {
	return &RouterStore{db: db}
}

// InsertDecision 写入一条决策。同一 (task_id, turn_id) 重复写入返回
// ErrRouterDecisionExists，调用方据此跳过重复触发（幂等闸门）。
var ErrRouterDecisionExists = errors.New("router decision already exists for task turn")

// ErrRouterDecisionNotFound 按 id / turn 找不到决策。
var ErrRouterDecisionNotFound = errors.New("router decision not found")

func (s *RouterStore) InsertDecision(ctx context.Context, decision *RouterDecision) error {
	if decision == nil {
		return errors.New("router decision required")
	}
	decision.ID = strings.TrimSpace(decision.ID)
	decision.TaskID = strings.TrimSpace(decision.TaskID)
	decision.TurnID = strings.TrimSpace(decision.TurnID)
	if decision.ID == "" || decision.TaskID == "" || decision.TurnID == "" {
		return errors.New("router decision id, task id and turn id required")
	}
	now := time.Now().UTC()
	if decision.CreatedAt.IsZero() {
		decision.CreatedAt = now
	}
	decision.UpdatedAt = now
	actions, err := json.Marshal(decision.Actions)
	if err != nil {
		return fmt.Errorf("marshal router actions: %w", err)
	}
	legacy := ""
	if decision.LegacyAction != nil {
		raw, err := json.Marshal(decision.LegacyAction)
		if err != nil {
			return fmt.Errorf("marshal legacy action: %w", err)
		}
		legacy = string(raw)
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO router_decisions (
  id, task_id, root_id, scope, owner_id, user_activity_id, placeholder_activity_id,
  trigger_kind, trigger_ref, had_tool_calls, router_session_key, turn_id, brief_hash, brief_json,
  actions_json, status, applied_seq, legacy_action_json, agreement, error,
  latency_ms, prompt_tokens, completion_tokens, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		decision.ID, decision.TaskID, decision.RootID, string(decision.Scope), decision.OwnerID,
		decision.UserActivityID, decision.PlaceholderActivityID, string(decision.TriggerKind),
		decision.TriggerRef, decision.HadToolCalls, decision.RouterSessionKey, decision.TurnID, decision.BriefHash,
		decision.BriefJSON, string(actions), string(decision.Status), decision.AppliedSeq,
		legacy, decision.Agreement, decision.Error, decision.LatencyMS,
		decision.PromptTokens, decision.CompletionTokens,
		decision.CreatedAt.Format(routerTimeLayout), decision.UpdatedAt.Format(routerTimeLayout))
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
			return ErrRouterDecisionExists
		}
		return err
	}
	return nil
}

func (s *RouterStore) DecisionByTurn(ctx context.Context, taskID, turnID string) (*RouterDecision, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+routerDecisionColumns+` FROM router_decisions WHERE task_id = ? AND turn_id = ? LIMIT 1`,
		strings.TrimSpace(taskID), strings.TrimSpace(turnID))
	return scanRouterDecision(row)
}

func (s *RouterStore) GetDecision(ctx context.Context, id string) (*RouterDecision, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+routerDecisionColumns+` FROM router_decisions WHERE id = ? LIMIT 1`, strings.TrimSpace(id))
	return scanRouterDecision(row)
}

// ListDecisions 按时间倒序返回决策。before 非零时只返回更早的记录；
// limit 默认 50，上限 200。
func (s *RouterStore) ListDecisions(ctx context.Context, taskID string, limit int, before time.Time) ([]*RouterDecision, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, errors.New("task id required")
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	query := `SELECT ` + routerDecisionColumns + ` FROM router_decisions WHERE task_id = ?`
	args := []any{taskID}
	if !before.IsZero() {
		query += ` AND created_at < ?`
		args = append(args, before.UTC().Format(routerTimeLayout))
	}
	query += ` ORDER BY created_at DESC, rowid DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*RouterDecision, 0, limit)
	for rows.Next() {
		decision, err := scanRouterDecision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, decision)
	}
	return out, rows.Err()
}

// LatestProblemDecision 返回 root 下最近一条带错误的决策，供诊断面板显示。
func (s *RouterStore) LatestProblemDecision(ctx context.Context, rootID string) (*RouterDecision, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+routerDecisionColumns+`
FROM router_decisions
WHERE root_id = ? AND error <> ''
ORDER BY created_at DESC, rowid DESC LIMIT 1`, strings.TrimSpace(rootID))
	decision, err := scanRouterDecision(row)
	if errors.Is(err, ErrRouterDecisionNotFound) {
		return nil, nil
	}
	return decision, err
}

// RecoverApplyingDecisions 把进程崩溃时停在 applying 的决策标记为 failed。
// P0 没有 applying；P1 的 apply 恢复用同一条路径避免「永远 applying」。
func (s *RouterStore) RecoverApplyingDecisions(ctx context.Context, reason string) (int64, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "router apply interrupted"
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE router_decisions
SET status = ?, error = ?, updated_at = ?
WHERE status = ?`,
		string(RouterDecisionFailed), reason, time.Now().UTC().Format(routerTimeLayout), string(RouterDecisionApplying))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ClaimAppliedSeq 是 route 模式的动作幂等闸门：只有 applied_seq 精确等于本次
// 动作的 seq 时才把它推进到 seq+1。返回 false 表示这一条已经应用过（或决策
// 已不在 applying），调用方必须跳过，不能重复建活动/开 Run。
//
// 运行期事件不用它做闸门：那里的副作用 ID 是确定的，反过来「先推游标、再写
// 效果」会留下一条永久跳过的汇报（见 AdvanceAppliedSeq）。
func (s *RouterStore) ClaimAppliedSeq(ctx context.Context, id string, seq int) (bool, error) {
	if seq < 0 {
		return false, errors.New("router action seq must be >= 0")
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE router_decisions
SET applied_seq = ?, updated_at = ?
WHERE id = ? AND applied_seq = ? AND status = ?`,
		seq+1, time.Now().UTC().Format(routerTimeLayout), strings.TrimSpace(id), seq, string(RouterDecisionApplying))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// AdvanceAppliedSeq 推进运行期事件决策的进度游标。运行期副作用靠确定 effect ID
// 幂等，游标只是观测值：它不要求 seq 精确衔接，也不能反过来充当副作用闸门。
func (s *RouterStore) AdvanceAppliedSeq(ctx context.Context, id string, seq int) error {
	if seq < 0 {
		return errors.New("router action seq must be >= 0")
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE router_decisions
SET applied_seq = ?, updated_at = ?
WHERE id = ? AND status = ? AND applied_seq < ?`,
		seq+1, time.Now().UTC().Format(routerTimeLayout), strings.TrimSpace(id),
		string(RouterDecisionApplying), seq+1)
	return err
}

// RouterLaunchEffect 是一次运行期动作的外部启动记录，主键就是 Router 决策的
// (decision_id, seq)。Started 只说明 Agent 回合或 Workflow Run 已交给执行器，
// **不是完成**：回合是否成功、Run 是否结算仍由各自的会话/Run 状态表达。
// Started=false 只登记了启动意图，进程可能在真正启动之前崩溃；重放时不能仅凭
// 这一行跳过，还要核对活动状态和 Run 链接。
type RouterLaunchEffect struct {
	DecisionID string
	Seq        int
	Kind       string
	Started    bool
	ActivityID string
	RunID      string
	CreatedAt  time.Time
	StartedAt  time.Time
}

// ErrRouterLaunchEffectNotFound 表示这条动作还没有启动记录。
var ErrRouterLaunchEffectNotFound = errors.New("router launch effect not found")

// ErrRouterLaunchKindMismatch 表示同一 (decision, seq) 已经登记为另一种动作
// 类型。启动账本以 (decision_id, seq) 为键，类型必须一致；否则重放会把一条
// 已存在的启动意图当成另一种动作的证据，张冠李戴。BeginRouteLaunch 不再静默吞掉。
var ErrRouterLaunchKindMismatch = errors.New("router launch effect kind mismatch")

func validateRouterLaunchKey(decisionID, kind string, seq int) error {
	if strings.TrimSpace(decisionID) == "" {
		return errors.New("router launch decision id required")
	}
	if seq < 0 {
		return errors.New("router launch seq must be >= 0")
	}
	if strings.TrimSpace(kind) == "" {
		return errors.New("router launch kind required")
	}
	return nil
}

// BeginRouteLaunch 登记启动意图。won=true 表示本次新建了 pending 记录，调用方
// 拥有这次交付；won=false 且无错误表示同一 (decision, seq) 的 pending 记录已经
// 存在（崩溃后重放），调用方仍需结合活动/Run 证据决定是否重新交付启动。同一键
// 已登记为另一种动作类型时返回 ErrRouterLaunchKindMismatch，绝不静默忽略。
func (s *RouterStore) BeginRouteLaunch(ctx context.Context, decisionID, kind string, seq int) (bool, error) {
	if err := validateRouterLaunchKey(decisionID, kind, seq); err != nil {
		return false, err
	}
	decisionID = strings.TrimSpace(decisionID)
	kind = strings.TrimSpace(kind)
	res, err := s.db.ExecContext(ctx, `
INSERT OR IGNORE INTO router_launch_effects
  (decision_id, seq, kind, started, activity_id, run_id, created_at, started_at)
VALUES (?, ?, ?, 0, '', '', ?, '')`,
		decisionID, seq, kind, time.Now().UTC().Format(routerTimeLayout))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n > 0 {
		return true, nil
	}
	var existingKind string
	err = s.db.QueryRowContext(ctx, `
SELECT kind FROM router_launch_effects WHERE decision_id = ? AND seq = ?`, decisionID, seq).Scan(&existingKind)
	if errors.Is(err, sql.ErrNoRows) {
		// 记录在插入与回读之间被清掉：当作未登记、可重试，交给下一次重放。
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(existingKind) != kind {
		return false, fmt.Errorf("%w: existing=%q requested=%q", ErrRouterLaunchKindMismatch, existingKind, kind)
	}
	return false, nil
}

// MarkRouteLaunchStarted 把启动意图落成「已交付执行器」。幂等且单调：started 只
// 前进不回退；activity_id / run_id / started_at 只在原值为空时写入，绝不覆盖先到
// 的获胜证据。写不到行时返回 ErrRouterLaunchEffectNotFound。
func (s *RouterStore) MarkRouteLaunchStarted(ctx context.Context, decisionID string, seq int, activityID, runID string) error {
	if strings.TrimSpace(decisionID) == "" || seq < 0 {
		return errors.New("invalid router launch key")
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE router_launch_effects
SET started = 1,
    activity_id = CASE WHEN activity_id = '' THEN ? ELSE activity_id END,
    run_id = CASE WHEN run_id = '' THEN ? ELSE run_id END,
    started_at = CASE WHEN started_at = '' THEN ? ELSE started_at END
WHERE decision_id = ? AND seq = ?`,
		strings.TrimSpace(activityID), strings.TrimSpace(runID),
		time.Now().UTC().Format(routerTimeLayout), strings.TrimSpace(decisionID), seq)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrRouterLaunchEffectNotFound
	}
	return nil
}

// RouteLaunchEffect 读取一条启动记录。started=false 时调用方必须结合活动/Run
// 证据决定重放是否需要真正启动；started=true 只代表启动发生过，不代表成功。
func (s *RouterStore) RouteLaunchEffect(ctx context.Context, decisionID string, seq int) (*RouterLaunchEffect, error) {
	if strings.TrimSpace(decisionID) == "" || seq < 0 {
		return nil, errors.New("invalid router launch key")
	}
	var effect RouterLaunchEffect
	var started int
	var createdAt, startedAt string
	err := s.db.QueryRowContext(ctx, `
SELECT kind, started, activity_id, run_id, created_at, started_at
FROM router_launch_effects WHERE decision_id = ? AND seq = ?`,
		strings.TrimSpace(decisionID), seq).Scan(
		&effect.Kind, &started, &effect.ActivityID, &effect.RunID, &createdAt, &startedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrRouterLaunchEffectNotFound
	}
	if err != nil {
		return nil, err
	}
	effect.DecisionID = strings.TrimSpace(decisionID)
	effect.Seq = seq
	effect.Started = started != 0
	effect.CreatedAt = parseRouterTime(createdAt)
	effect.StartedAt = parseRouterTime(startedAt)
	return &effect, nil
}

// DeleteInterruptedDecision 删掉一行「模型回合根本没跑完」的 applying 决策：
// 没有任何动作、游标未推进、也没有会话键。三条前提之外一律拒绝，避免误删
// 已经产生副作用的决策。删掉之后事件回合可以重新调模型；没有动作就没有
// 可见副作用可重复。
func (s *RouterStore) DeleteInterruptedDecision(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
DELETE FROM router_decisions
WHERE id = ? AND status = ? AND applied_seq = 0
  AND actions_json IN ('[]', '', 'null') AND router_session_key = ''`,
		strings.TrimSpace(id), string(RouterDecisionApplying))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// SweepStaleInterruptedDecisions 回收「停留太久、已经不可能被推进」的 applying 决策。
//
// 触发场景是进程重启：apply 进行到一半时宿主被杀，内存里的推进逻辑消失，而
// 决策行留在 applying。分两类处理，判据是**有没有可能重复执行副作用**：
//
//   - 无动作、游标未推进、无会话键：模型回合根本没跑完，删掉即可（与
//     DeleteInterruptedDecision 同一前提）。删前先清 activity 的
//     router_decision_id，不留悬空引用。
//   - 有动作：不删，避免丢掉已生成的内容；只有同 turn 没有任何 pending/claimed
//     事件（replay 永远不会来）时才标 failed，让界面不再显示「应用中断」。
//
// 同 turn 还有 pending/claimed 事件的行原样留给 replay —— 那条路径会重新应用
// 动作，提前判死反而会丢掉一次真实推进。
func (s *RouterStore) SweepStaleInterruptedDecisions(ctx context.Context, olderThan time.Duration, reason string) (deleted, failed int64, err error) {
	if olderThan <= 0 {
		olderThan = 5 * time.Minute
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "interrupted: no replayable event"
	}
	cutoff := time.Now().UTC().Add(-olderThan).Format(routerTimeLayout)
	rows, err := s.db.QueryContext(ctx, `
SELECT id, task_id, turn_id, actions_json, applied_seq, router_session_key
FROM router_decisions
WHERE status = ? AND updated_at < ?
ORDER BY updated_at ASC`,
		string(RouterDecisionApplying), cutoff)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	type staleDecision struct {
		id, taskID, turnID, actionsJSON, sessionKey string
		appliedSeq                                  int
	}
	var stale []staleDecision
	for rows.Next() {
		var d staleDecision
		if err := rows.Scan(&d.id, &d.taskID, &d.turnID, &d.actionsJSON, &d.appliedSeq, &d.sessionKey); err != nil {
			return 0, 0, err
		}
		stale = append(stale, d)
	}
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	for _, d := range stale {
		sideEffectFree := d.appliedSeq == 0 && strings.TrimSpace(d.sessionKey) == "" &&
			isEmptyRouterActionsJSON(d.actionsJSON)
		if sideEffectFree {
			ok, err := s.deleteDecisionClearingActivities(ctx, d.id)
			if err != nil {
				return deleted, failed, err
			}
			if ok {
				deleted++
			}
			continue
		}
		replayable, err := s.hasReplayableEvent(ctx, d.taskID, d.turnID)
		if err != nil {
			return deleted, failed, err
		}
		if replayable {
			continue
		}
		if err := s.MarkDecisionStatus(ctx, d.id, RouterDecisionFailed, reason); err != nil &&
			!errors.Is(err, ErrRouterDecisionNotFound) {
			return deleted, failed, err
		}
		failed++
	}
	return deleted, failed, nil
}

func isEmptyRouterActionsJSON(raw string) bool {
	switch strings.TrimSpace(raw) {
	case "", "null", "[]":
		return true
	}
	return false
}

// hasReplayableEvent 判断这个 turn 是否还有事件会被 replay 重新应用。
//
// 只看 pending/claimed：done/failed/skipped 的事件不会再碰这行决策。turn_id 为
// 空时不可能有事件认领它，直接返回 false。
func (s *RouterStore) hasReplayableEvent(ctx context.Context, taskID, turnID string) (bool, error) {
	taskID = strings.TrimSpace(taskID)
	turnID = strings.TrimSpace(turnID)
	if taskID == "" || turnID == "" {
		return false, nil
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `
SELECT COUNT(1) FROM router_events
WHERE task_id = ? AND turn_id = ? AND status IN (?, ?)`,
		taskID, turnID, RouterEventPending, RouterEventClaimed).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// deleteDecisionClearingActivities 在同一事务里清引用再删决策，避免中途失败留下
// 指向不存在决策的 activity。复用 DeleteInterruptedDecision 的三条前提做最后一道
// 闸门（查询与删除之间决策可能已被推进）。
func (s *RouterStore) deleteDecisionClearingActivities(ctx context.Context, id string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
UPDATE task_activities SET router_decision_id = '' WHERE router_decision_id = ?`,
		id); err != nil {
		return false, err
	}
	res, err := tx.ExecContext(ctx, `
DELETE FROM router_decisions
WHERE id = ? AND status = ? AND applied_seq = 0
  AND actions_json IN ('[]', '', 'null') AND router_session_key = ''`,
		id, string(RouterDecisionApplying))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	return true, tx.Commit()
}

// MarkDecisionStatus 只改状态与错误文案，不重写动作/会话。route 模式应用完成
// 或失败时用它，避免把已经落库的 actions_json 再序列化一遍。
func (s *RouterStore) MarkDecisionStatus(ctx context.Context, id string, status RouterDecisionStatus, errText string) error {
	res, err := s.db.ExecContext(ctx, `
UPDATE router_decisions SET status = ?, error = ?, updated_at = ? WHERE id = ?`,
		string(status), errText, time.Now().UTC().Format(routerTimeLayout), strings.TrimSpace(id))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrRouterDecisionNotFound
	}
	return nil
}

func (s *RouterStore) UpdateDecisionResult(ctx context.Context, id string, status RouterDecisionStatus, actions []RouterAction, routerSessionKey, agreement, errText string, latencyMS, promptTokens, completionTokens int) error {
	actionsJSON, err := json.Marshal(actions)
	if err != nil {
		return fmt.Errorf("marshal router actions: %w", err)
	}
	if actions == nil {
		actionsJSON = []byte("[]")
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE router_decisions
SET status = ?, actions_json = ?, router_session_key = ?, agreement = ?, error = ?, latency_ms = ?,
    prompt_tokens = ?, completion_tokens = ?, updated_at = ?
WHERE id = ?`,
		string(status), string(actionsJSON), strings.TrimSpace(routerSessionKey), agreement, errText, latencyMS, promptTokens, completionTokens,
		time.Now().UTC().Format(routerTimeLayout), strings.TrimSpace(id))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("router decision not found")
	}
	return nil
}

const routerDecisionColumns = `id, task_id, root_id, scope, owner_id, user_activity_id,
placeholder_activity_id, trigger_kind, trigger_ref, had_tool_calls, router_session_key,
turn_id, brief_hash, brief_json, actions_json, status, applied_seq, legacy_action_json,
agreement, error, latency_ms, prompt_tokens, completion_tokens, created_at, updated_at`

func scanRouterDecision(row scanner) (*RouterDecision, error) {
	var (
		decision               RouterDecision
		scope, triggerKind     string
		actionsRaw, legacyRaw  string
		createdRaw, updatedRaw string
	)
	if err := row.Scan(
		&decision.ID, &decision.TaskID, &decision.RootID, &scope, &decision.OwnerID,
		&decision.UserActivityID, &decision.PlaceholderActivityID, &triggerKind,
		&decision.TriggerRef, &decision.HadToolCalls, &decision.RouterSessionKey, &decision.TurnID,
		&decision.BriefHash, &decision.BriefJSON, &actionsRaw, &decision.Status,
		&decision.AppliedSeq, &legacyRaw, &decision.Agreement, &decision.Error,
		&decision.LatencyMS, &decision.PromptTokens, &decision.CompletionTokens,
		&createdRaw, &updatedRaw,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrRouterDecisionNotFound
		}
		return nil, err
	}
	decision.Scope = RouterScope(scope)
	decision.TriggerKind = RouterTriggerKind(triggerKind)
	if strings.TrimSpace(actionsRaw) != "" {
		if err := json.Unmarshal([]byte(actionsRaw), &decision.Actions); err != nil {
			return nil, fmt.Errorf("decode router actions: %w", err)
		}
	}
	if strings.TrimSpace(legacyRaw) != "" {
		var legacy RouterLegacyAction
		if err := json.Unmarshal([]byte(legacyRaw), &legacy); err == nil {
			decision.LegacyAction = &legacy
		}
	}
	decision.CreatedAt = parseRouterTime(createdRaw)
	decision.UpdatedAt = parseRouterTime(updatedRaw)
	return &decision, nil
}

func parseRouterTime(raw string) time.Time {
	parsed, err := time.Parse(routerTimeLayout, raw)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

func formatRouterTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(routerTimeLayout)
}
