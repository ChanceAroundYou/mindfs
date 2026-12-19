package agentgw

import "context"

// DeletePendingApproval 删除尚未决定的本地审批行，供双写镜像失败时回滚。
// 只允许删除 pending，已决定或执行中的审批不能被静默抹除。
func (s *ApprovalStore) DeletePendingApproval(ctx context.Context, userID, id string) error {
	if s == nil || s.db == nil {
		return ErrApprovalStoreNotReady
	}
	a, err := s.load(ctx, userID, id)
	if err != nil {
		return err
	}
	if a.Status != ApprovalPending {
		return ErrApprovalAlreadyDecided
	}
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM action_approvals WHERE id = ? AND user_id = ? AND status = ?`,
		a.ID, userID, string(ApprovalPending))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrApprovalAlreadyDecided
	}
	s.publish(a.ID)
	return nil
}
