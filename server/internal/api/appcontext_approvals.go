package api

import (
	"context"
	"log"
	"mindfs/server/internal/kanban"
	"strings"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/channels/feishu"
	"mindfs/server/internal/notify"
	"mindfs/server/internal/session"
)

// notifyApprovalCreated 处理新审批卡的对外可见面：WS 增量广播、发起会话的
// approval_waiting 徽标、以及只读提醒（notifyscript / WebPush / Feishu Notice）。
// 绝不注册 Feishu 交互卡片 —— 决定权只在浏览器（§3.2 工具面门禁）。
func (s *AppContext) notifyApprovalCreated(ctx context.Context, a agentgw.Approval) error {
	if s == nil {
		return nil
	}
	s.GetSessionStreamHub().BroadcastAll(WSResponse{
		Type:    "approval.created",
		Payload: map[string]any{"approval": a},
	})
	s.setApprovalWaiting(a, true)

	payload := notify.Payload{
		Type:  "approval.waiting",
		Title: "需要审批",
		Body:  notify.PlainText(strings.TrimSpace(a.Summary), notify.BodyMaxRunes),
		Tag:   "approval-" + a.ID,
		Data: map[string]any{
			"approval_id": a.ID,
			"target_node": a.TargetNode,
			"action_kind": a.ActionKind,
		},
	}
	s.notifyPayload(ctx, payload.Tag, payload)

	if s.Feishu != nil {
		if err := s.Feishu.Notify(ctx, feishu.Notice{
			CardID:  "approval-" + a.ID,
			Kind:    feishu.KindNotice,
			NodeID:  a.OriginNode,
			RootID:  a.OriginRootID,
			Summary: a.Summary,
			Text:    a.Summary,
		}); err != nil {
			return err
		}
	}
	return nil
}

// notifyApprovalSettled 处理审批卡落终态：广播 approval.updated 并清发起会话徽标。
func (s *AppContext) notifyApprovalSettled(_ context.Context, a agentgw.Approval) error {
	if s == nil {
		return nil
	}
	s.GetSessionStreamHub().BroadcastAll(WSResponse{
		Type:    "approval.updated",
		Payload: map[string]any{"approval": a},
	})
	s.setApprovalWaiting(a, false)
	return nil
}

// setApprovalWaiting 在发起会话行上置/清 approval_waiting 徽标（origin 缺失时不动作）。
func (s *AppContext) setApprovalWaiting(a agentgw.Approval, waiting bool) {
	root := strings.TrimSpace(a.OriginRootID)
	key := strings.TrimSpace(a.OriginSession)
	if root == "" || key == "" {
		return
	}
	v := waiting
	s.updateSessionAuxFlags(root, key, session.SessionAuxFlagsPatch{ApprovalWaiting: &v})
}

func (s *AppContext) PendingApprovalChanged(ctx context.Context, ask kanban.PendingAsk) {
	if s == nil || s.Kanban == nil {
		return
	}
	s.GetSessionStreamHub().BroadcastAll(WSResponse{Type: "pending_asks.changed", Payload: map[string]any{}})
	if ask.SessionKey == "" {
		return
	}
	l := kanban.NewPendingAskApprovalLifecycle(s.Kanban, s.RuntimeUserID)
	rows, err := l.UserActionApprovals(ctx, ask.UserID)
	if err != nil {
		log.Printf("[approvals] waiting.error err=%v", err)
		return
	}
	waiting := false
	for _, row := range rows {
		if row.RootID == ask.RootID && row.SessionKey == ask.SessionKey {
			waiting = true
			break
		}
	}
	s.updateSessionAuxFlags(ask.RootID, ask.SessionKey, session.SessionAuxFlagsPatch{ApprovalWaiting: &waiting})
}
