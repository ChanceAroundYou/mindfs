package agentgw

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

func (s *ApprovalStore) byDecisionID(ctx context.Context, decisionID string) (Approval, error) {
	return scanApproval(s.db.QueryRowContext(ctx,
		`SELECT `+approvalColumns+` FROM action_approvals WHERE decision_id = ?`, decisionID))
}

// GetByDecisionID 返回绑定到 decision_id 的既有审批，用于双写前判断本次
// Create 是否会新建行，避免镜像失败时误删重放请求对应的原审批。
func (s *ApprovalStore) GetByDecisionID(ctx context.Context, decisionID string) (Approval, error) {
	if s == nil || s.db == nil {
		return Approval{}, ErrApprovalStoreNotReady
	}
	decisionID = strings.TrimSpace(decisionID)
	if decisionID == "" {
		return Approval{}, ErrApprovalNotFound
	}
	a, err := s.byDecisionID(ctx, decisionID)
	if errors.Is(err, sql.ErrNoRows) {
		return Approval{}, ErrApprovalNotFound
	}
	if err != nil {
		return Approval{}, err
	}
	return a, nil
}

func migrateApprovalDecisionID(db *sql.DB) error {
	_, err := db.Exec(`ALTER TABLE action_approvals ADD COLUMN decision_id TEXT NOT NULL DEFAULT ''`)
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
		return err
	}
	return nil
}

// approvalDecisionReplay 判定同一 decision_id 的重复创建：请求一致时幂等返回
// 已有行（终态也不重置、不再次执行）；动作/目标/载荷/前提/身份任一不同则冲突，
// 旧行与 decision 关联保持不变。
func approvalDecisionReplay(existing Approval, in ApprovalRequest, userID, target, decisionID string) (Approval, error) {
	if existing.DecisionID != decisionID || !approvalRequestMatches(existing, in, userID, target) {
		return Approval{}, fmt.Errorf("%w: decision %q belongs to a different approval request",
			ErrApprovalDecisionConflict, decisionID)
	}
	return existing, nil
}

func approvalRequestMatches(a Approval, in ApprovalRequest, userID, target string) bool {
	return a.UserID == userID &&
		a.OriginNode == in.OriginNode &&
		a.OriginRootID == in.OriginRootID &&
		a.OriginSession == in.OriginSession &&
		a.OriginTaskID == in.OriginTaskID &&
		a.CallerRole == in.CallerRole &&
		a.CallerAgent == in.CallerAgent &&
		a.Reason == in.Reason &&
		a.TargetNode == target &&
		a.TargetRootID == in.TargetRootID &&
		a.ActionKind == in.ActionKind &&
		a.Summary == in.Summary &&
		approvalMapEqual(a.Payload, in.Payload) &&
		approvalMapEqual(a.Precondition, in.Precondition)
}

func approvalMapEqual(a, b map[string]any) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	aj, ok := approvalCanonicalJSON(a)
	if !ok {
		return false
	}
	bj, ok := approvalCanonicalJSON(b)
	return ok && aj == bj
}

func approvalCanonicalJSON(value any) (string, bool) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", false
	}
	var normalized any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return "", false
	}
	raw, err = json.Marshal(normalized)
	if err != nil {
		return "", false
	}
	return string(raw), true
}

func isApprovalUniqueConstraint(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "unique constraint")
}
