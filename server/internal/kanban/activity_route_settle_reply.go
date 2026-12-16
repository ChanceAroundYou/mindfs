package kanban

// settle_direct_reply 的应用侧：把卡在 pending/running 的直连回复结算掉。
//
// 与 applyRouteRetryDirect 的区别是不重开一轮，也不要求来源留言：它只对着那条
// 回复行收口，并留一条用户可见的回执（不打断状态用户在界面上看不到变化，不说话
// 就会以为什么都没发生）。

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

func (s *ActivityService) applyRouteSettleDirectReply(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	activityID := strings.TrimSpace(action.NodeRunID)
	if activityID == "" {
		return errors.New("settle_direct_reply: reply id required")
	}
	reply, err := s.activities.Get(ctx, activityID)
	if err != nil {
		return fmt.Errorf("settle_direct_reply: 回复 %s 读不到：%w", activityID, err)
	}
	if reply.TaskID != task.ID {
		return fmt.Errorf("settle_direct_reply: 回复 %s 不属于本任务", activityID)
	}
	if reply.Type != ActivityTypeAgentReply {
		return fmt.Errorf("settle_direct_reply: %s 不是 agent 回复，不能结算", activityID)
	}
	if reply.Status != ActivityStatusPending && reply.Status != ActivityStatusRunning {
		// 已经结算过：这一轮不用再动，也不报错（决策可能被重放）。
		return nil
	}

	reason := strings.TrimSpace(action.Reason)
	if reason == "" {
		reason = "Router 判断这条回复不用再等"
	}
	summary := "Router 收口：" + reason
	updated, changed, err := s.activities.SettleOrphanReply(ctx, activityID, summary)
	if err != nil {
		return fmt.Errorf("settle_direct_reply: %w", err)
	}
	if changed && updated != nil {
		s.broadcastUpdatedByID(ctx, updated.ID, map[string]any{
			"status":  ActivityStatusCancelled,
			"summary": summary,
			"body":    "",
		})
		// 运行中的进度正文不属于终态，留着会被当成结果文案。
		_ = s.activities.ClearBody(ctx, updated.ID)
	}
	body := "已收口这条卡住的回复（" + activityID + "）：" + reason +
		"。回复不再算「正在生成」，收尾机检里的 no_live_reply 会因此通过。"
	activity := &TaskActivity{
		ID:     "route-settle:" + decision.ID + ":" + strconv.Itoa(action.Seq),
		TaskID: decision.TaskID, RootID: task.RootID,
		Type: ActivityTypeAttention, Author: "system", Role: "system",
		Status: ActivityStatusCompleted,
		Class:  ActivityClassDiagnostic,
		Body:   body,
	}
	_, err = s.applyVisibleSystemRow(ctx, activity)
	return err
}