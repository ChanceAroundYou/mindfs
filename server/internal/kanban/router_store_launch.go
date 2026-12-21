package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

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
	return s.beginRouteLaunchIntent(ctx, decisionID, kind, seq, "")
}

// BeginRouteLaunchWithRun 是结构化启动登记（G-WTQ 退役）：Run ID 由
// (decision_id, seq) 确定性派生（routeLaunchRunID），启动前已知，随登记写入
// 账本。这样 Router-owned 判据（routerEventOriginForRun）不依赖 Activity 行，
// 也不存在「Run 已创建 → Mark 记账」之间的毫秒级窗口丢归属。started 仍只由
// MarkRouteLaunchStarted 写入；重放语义与 BeginRouteLaunch 完全一致。
func (s *RouterStore) BeginRouteLaunchWithRun(ctx context.Context, decisionID, kind string, seq int, runID string) (bool, error) {
	return s.beginRouteLaunchIntent(ctx, decisionID, kind, seq, strings.TrimSpace(runID))
}

func (s *RouterStore) beginRouteLaunchIntent(ctx context.Context, decisionID, kind string, seq int, runID string) (bool, error) {
	if err := validateRouterLaunchKey(decisionID, kind, seq); err != nil {
		return false, err
	}
	decisionID = strings.TrimSpace(decisionID)
	kind = strings.TrimSpace(kind)
	var res sql.Result
	var err error
	if runID == "" {
		res, err = s.db.ExecContext(ctx, `
INSERT OR IGNORE INTO router_launch_effects
  (decision_id, seq, kind, started, activity_id, run_id, created_at, started_at)
VALUES (?, ?, ?, 0, '', '', ?, '')`,
			decisionID, seq, kind, time.Now().UTC().Format(routerTimeLayout))
	} else {
		res, err = s.db.ExecContext(ctx, `
INSERT OR IGNORE INTO router_launch_effects
  (decision_id, seq, kind, started, activity_id, run_id, created_at, started_at)
VALUES (?, ?, ?, 0, '', ?, ?, '')`,
			decisionID, seq, kind, runID, time.Now().UTC().Format(routerTimeLayout))
	}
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

// LaunchEffectByRun 按 Run ID 反查启动账本。结构化启动在登记时就写入确定性
// run_id，所以这是 Router-owned Run 的权威判据（routerEventOriginForRun），
// 不依赖 Activity 行。找不到返回 ErrRouterLaunchEffectNotFound。
func (s *RouterStore) LaunchEffectByRun(ctx context.Context, runID string) (*RouterLaunchEffect, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, errors.New("run id required")
	}
	var effect RouterLaunchEffect
	var started int
	var createdAt, startedAt string
	err := s.db.QueryRowContext(ctx, `
SELECT decision_id, seq, kind, started, activity_id, run_id, created_at, started_at
FROM router_launch_effects WHERE run_id = ?
ORDER BY rowid DESC LIMIT 1`, runID).Scan(
		&effect.DecisionID, &effect.Seq, &effect.Kind, &started,
		&effect.ActivityID, &effect.RunID, &createdAt, &startedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrRouterLaunchEffectNotFound
	}
	if err != nil {
		return nil, err
	}
	effect.Started = started != 0
	effect.CreatedAt = parseRouterTime(createdAt)
	effect.StartedAt = parseRouterTime(startedAt)
	return &effect, nil
}
