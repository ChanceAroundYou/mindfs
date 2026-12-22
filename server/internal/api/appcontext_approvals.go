package api

import (
	"context"
	"log"
	"mindfs/server/internal/kanban"
	"strings"

	"mindfs/server/internal/channels/feishu"
	"mindfs/server/internal/notify"
	"mindfs/server/internal/session"
)

func (s *AppContext) NotifyPendingApprovalCreated(ctx context.Context, ask kanban.PendingAsk) error {
	s.PendingApprovalChanged(ctx, ask)
	a := localApprovalView(ask)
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
