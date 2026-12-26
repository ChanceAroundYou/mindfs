package api

import (
	"context"
	"log"
	"strings"
	"time"

	agenttypes "mindfs/server/internal/agent/types"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/session"
)

func (s *AppContext) ClearTaskAuxFlagsForSession(rootID, sessionKey string) {
	empty := ""
	no := false
	// 新一轮的用户消息已经在路上 ⇒ 上一轮的"等你回答"作废（这条入口覆盖的正是
	// 用户在输入框直接回一句的情形：那时不一定有 tool_update complete 事件）。
	s.GetSessionStreamHub().MarkSessionAwaiting(rootID, sessionKey, "", false)
	// 任务行只清错误（G-WTQ：aux 徽标旗退役，last_error 是唯一错误字段）。
	// 为什么任务行也要清：turn_settled 只在失败时写，成功后任务上的旧错误会一直
	// 挂到下一次失败才被覆盖。用户这一轮开口 = 旧错误已被新指令取代。
	s.updateTaskLastErrorForSession(rootID, sessionKey, "")
	s.updateSessionAuxFlags(rootID, sessionKey, session.SessionAuxFlagsPatch{
		AskUserWaiting: &no,
		HasPlan:        &no,
		HasTodos:       &no,
		HasTask:        &no,
		LastError:      &empty,
	})
}

func (s *AppContext) UpdateTaskSessionErrorForSession(rootID, sessionKey, message string) {
	trimmed := strings.TrimSpace(message)
	if trimmed == "" {
		return
	}
	s.updateTaskLastErrorForSession(rootID, sessionKey, trimmed)
	s.updateSessionAuxFlags(rootID, sessionKey, session.SessionAuxFlagsPatch{
		LastError: &trimmed,
	})
}

// EndSessionTurn 是**回合的唯一终结器**：通知 → 广播 session.done → 按回合 mindfs_id 清 pending。
//
// 所有「这一轮结束了」的边（成功 / 出错 / 取消 / 父轮收尾 / panic）都必须走到这里，
// 且必须带**置 pending 时拿到的同一个 turnID**。清理按身份比对（见
// StreamHub.ClearSessionPending），因此：
//   - 迟到或重复的 done 是 no-op（不会抹掉新轮的灯）；
//   - 正常 done 幂等；
//   - 调用方用 defer 保证 panic/提前 return 也必达 —— 这正是「灯不灭」的根治点。
func (s *AppContext) EndSessionTurn(rootID, sessionKey, requestID string, turnID string) {
	s.endSessionTurn(rootID, sessionKey, requestID, turnID, nil)
}

func (s *AppContext) endSessionTurn(rootID, sessionKey, requestID, turnID string, owner *kanban.RunflowNode) {
	s.finishExecution(rootID, sessionKey, requestID, turnID, owner, "")
}
func (s *AppContext) finishExecution(rootID, sessionKey, requestID, turnID string, owner *kanban.RunflowNode, executionID string) {
	hub := s.GetSessionStreamHub()
	pending, executionID, ok := hub.claimExecution(rootID, sessionKey, turnID, executionID)
	if !ok {
		return
	}
	// 输出水位随回合结束清零：下一轮从零算起，别拿上一轮的产出时刻当这一轮的进展。
	s.clearSessionTurnWatermark(rootID, sessionKey)
	// 提问卡兜底收口：放在清 pending 之前，避免同一会话在「收口—清 pending」
	// 之间起新轮又建出新的 waiting 卡后被误收。harness 取消回合时可能完全不发
	// tool update（Codex 当前如此），这里是最后一道防线。
	closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	s.closeTaskQuestions(closeCtx, rootID, sessionKey, "回合已结束，提问未回答")
	cancel()
	at := time.Now().UTC()
	if manager, err := s.GetSessionManager(rootID); err == nil && manager != nil {
		if err := manager.TouchUpdatedAt(context.Background(), sessionKey, at); err != nil {
			log.Printf("[turn] touch %s: %v", sessionKey, err)
			at = time.Time{}
		}
	} else {
		at = time.Time{}
	}
	resp, ok := hub.commitExecution(sessionKey, requestID, executionID, pending, at)
	if !ok {
		return
	}
	for _, client := range hub.GetSessionClientIDs(sessionKey, false) {
		hub.SendToClient(client, resp)
	}
	s.settleSessionTurnForRouter(rootID, sessionKey, pending.MindFSID, pending, owner)
	s.notifySessionDone(rootID, sessionKey, requestID, pending)
	// 收尾回合撞上冲突时会停下来等人（提示词要求不输出完成标记）。用户把冲突解掉、
	// 或无冲突地提交残留改动之后，下一轮对话结算时自动补做机械收尾 —— 不能再让用户
	// 必须记得「再点一次收尾」。必须放在清 pending 之后：TaskBusy 读的就是这个活跃位，
	// 提前调用会把这一轮误判成「agent 还在跑」而永远跳过。
	if svc, err := s.GetKanbanService(); err == nil && svc != nil {
		svc.ResumeBlockedWorktreeFinish(rootID, sessionKey)
	}

}

// settleSessionTurnForRouter 把一次会话回合写进 Router 账本（turn_settled）。
//
// 只由 EndSessionTurn（回合的唯一终结器）调用：成功 / 出错 / 取消 / panic 各条边
// 都会经过它，所以「三种回合各产一条」是结构性保证，而不是靠调用方自觉。
// 不是任务会话时 SettleSessionTurn 自己返回 false；本条链路只记日志，绝不因为
// Router 账本写不进去而拖住回合收尾。
func (s *AppContext) settleSessionTurnForRouter(rootID, sessionKey, turnID string, pending PendingSessionSnapshot, owner *kanban.RunflowNode) {
	if s == nil {
		return
	}
	svc, err := s.GetKanbanService()
	if err != nil || svc == nil {
		return
	}
	turnErr := s.sessionTurnError(rootID, sessionKey)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	excerpt := pending.TurnExcerpt
	if strings.TrimSpace(excerpt) == "" {
		excerpt = pending.Summary
	}
	inserted, err := svc.SettleSessionTurn(ctx, rootID, kanban.TurnSettledInput{
		Owner:      owner,
		SessionKey: sessionKey,
		TurnID:     turnID,
		Excerpt:    excerpt,
		ToolCalls:  pending.ToolCalls,
		Failed:     turnErr != "",
		Error:      turnErr,
	})
	if err != nil {
		log.Printf("[kanban] router.turn_settled.error root=%s session=%s turn=%s err=%v", rootID, sessionKey, turnID, err)
		return
	}
	if inserted {
		log.Printf("[kanban] router.turn_settled root=%s session=%s turn=%s failed=%v", rootID, sessionKey, turnID, turnErr != "")
	}
}

// sessionTurnError 读会话行 aux 里本轮的错误标记；空串表示这一轮没报过错。
//
// 唯一写入口是 BroadcastSessionError → UpdateTaskSessionErrorForSession，而每个
// 新回合的 OnStart 都会 ClearTaskAuxFlagsForSession 把它清空 —— 所以结算时读到
// 非空就一定是本轮内的失败，不会把上一轮的错误带进来。读失败按「没失败」处理：
// 账本只记日志，不能因为诊断读不到就把一整轮标红。
func (s *AppContext) sessionTurnError(rootID, sessionKey string) string {
	manager, err := s.GetSessionManager(rootID)
	if err != nil || manager == nil {
		return ""
	}
	sess, err := manager.GetMeta(context.Background(), sessionKey)
	if err != nil || sess == nil {
		return ""
	}
	return strings.TrimSpace(sess.Aux.LastError)
}

// noteSessionTurnOutput 记一帧输出到会话回合的输出水位（W3-1，见
// kanban/turn_watermark.go）。水位只在内存里，写库是节流的诊断副本；这条链路
// 任何失败都不能影响帧的广播。
func (s *AppContext) noteSessionTurnOutput(rootID, sessionKey string) {
	if s == nil {
		return
	}
	svc, err := s.GetKanbanService()
	if err != nil || svc == nil {
		return
	}
	svc.NoteSessionTurnOutput(context.Background(), rootID, sessionKey, time.Now().UTC())
}

// clearSessionTurnWatermark 在回合结束时丢掉水位。
func (s *AppContext) clearSessionTurnWatermark(rootID, sessionKey string) {
	if s == nil {
		return
	}
	svc, err := s.GetKanbanService()
	if err != nil || svc == nil {
		return
	}
	svc.ClearSessionTurnWatermark(rootID, sessionKey)
}

// updateSessionAwaitingFromEvent 把 ask_user 的生命周期镜像进 StreamHub（会话级的
// "等你回答"）。任务行不经这里：worker ask 的真值源是 pending_asks（G-WTQ 前
// 还写看板任务的 aux 旗，随 TaskAuxFlags 一起退役）。
//
// 会话行喂前端空心灯 —— 任务卡问的是"这个任务的流水卡在哪一步"，会话灯问的是
// "这条会话在等谁"，两者本来就是两条通道。
func (s *AppContext) updateSessionAwaitingFromEvent(rootID, sessionKey string, event *StreamEvent) {
	if s == nil {
		return
	}
	callID, awaiting, ok := askUserStreamEvent(event)
	if !ok {
		return
	}
	s.GetSessionStreamHub().MarkSessionAwaiting(rootID, sessionKey, callID, awaiting)
}

func (s *AppContext) updateTaskAuxFlagsFromEvent(rootID, sessionKey string, event *StreamEvent) {
	if s == nil || event == nil {
		return
	}
	if _, awaiting, ok := askUserStreamEvent(event); ok {
		// StreamHub 按 callID 区分了当前提问和旧回执。旧问收口时，下一问可能已在等待。
		value := awaiting || s.GetSessionStreamHub().AwaitingAnswer(sessionKey)
		// 会话行也必须镜像。问号徽标（SessionCardTopBadges）读的正是会话行的
		// aux_flags —— 少这一行，`ask_user_waiting` 只有清位没有置位，徽标
		// 永远不亮（2026-10-19 修）。
		s.updateSessionAuxFlagsFromTaskPatch(rootID, sessionKey, session.SessionAuxFlagsPatch{AskUserWaiting: &value})
		return
	}
	patch := session.SessionAuxFlagsPatch{}
	switch event.Type {
	case string(agenttypes.EventTypeToolCall):
		toolCall, ok := event.Data.(agenttypes.ToolCall)
		if !ok {
			return
		}
		switch toolCall.Kind {
		case agenttypes.ToolKindTask:
			value := true
			patch.HasTask = &value
		default:
			return
		}
	case string(agenttypes.EventTypePlanUpdate):
		value := true
		patch.HasPlan = &value
	case string(agenttypes.EventTypeTodoUpdate):
		value := true
		patch.HasTodos = &value
	default:
		return
	}
	s.updateSessionAuxFlagsFromTaskPatch(rootID, sessionKey, patch)
}

// updateTaskLastErrorForSession 写会话挂的任务的唯一错误字段（G-WTQ：原
// updateTaskAuxFlagsForSession 的 SessionError 通道）。空串 = 清除。
// 不经过 kanban.TaskStore：usecase 禁直调别域存储（layering.md）。
func (s *AppContext) updateTaskLastErrorForSession(rootID, sessionKey, lastError string) {
	if s == nil {
		return
	}
	manager, err := s.GetSessionManager(rootID)
	if err != nil {
		return
	}
	sess, err := manager.Get(context.Background(), sessionKey, 0)
	if err != nil || sess == nil || strings.TrimSpace(sess.TaskID) == "" {
		return
	}
	svc, err := s.GetKanbanService()
	if err != nil {
		return
	}
	if _, err := svc.UpdateTaskLastError(context.Background(), rootID, sess.TaskID, lastError); err != nil {
		log.Printf("[kanban] task.last_error.update.error root=%s task=%s session=%s err=%v", rootID, sess.TaskID, sessionKey, err)
	}
}

// updateSessionAuxFlags 写会话行的内容徽标（G-AD），与上面的任务行写入并列。
// 区别只有守卫：会话行不要求 sess.TaskID —— 普通聊天会话也落盘。
//
// 写完**必须广播**：会话列表项里的 aux_flags 是取列表那一刻的快照，不推的话
// 前端一直拿着旧值，要等下一次列表重拉（往往是这一轮结束）才纠正 ——
// 症状「答完徽标不灭，要会话结束才更新」（2026-10-20 用户实测）。
func (s *AppContext) updateSessionAuxFlags(rootID, sessionKey string, patch session.SessionAuxFlagsPatch) {
	if s == nil {
		return
	}
	manager, err := s.GetSessionManager(rootID)
	if err != nil {
		return
	}
	ctx := context.Background()
	if err := manager.UpdateSessionAuxFlags(ctx, sessionKey, patch); err != nil {
		log.Printf("[session] session.aux_flags.update.error root=%s session=%s err=%v", rootID, sessionKey, err)
		return
	}
	// 广播带的是**重读后的**会话行：aux_flags 必须是最新的（payload 里就是它）。
	if sess, err := manager.GetMeta(ctx, sessionKey); err == nil && sess != nil {
		s.BroadcastSessionMetaUpdated(rootID, sess)
	}
}

// clearSessionAskUserWaiting 清会话行的「等你回答」徽标（问号），并广播出去。
//
// 答题路径（WS session.answer_question）必须在**提交答案这一刻**就清：
// 原来只等 agent 把答案当 tool result 收下（tool_call_update complete）才清，
// 于是徽标一直亮到那一轮结束 —— 症状「答完不灭，要会话结束才更新」（2026-10-20）。
func (s *AppContext) clearSessionAskUserWaiting(rootID, sessionKey string) {
	// 上一问的回执可能晚于下一问。落盘期间若有新问题到达，重新同步徽标。
	hub := s.GetSessionStreamHub()
	if hub.AwaitingAnswer(sessionKey) {
		return
	}
	waiting := false
	s.updateSessionAuxFlags(rootID, sessionKey, session.SessionAuxFlagsPatch{AskUserWaiting: &waiting})
	if hub.AwaitingAnswer(sessionKey) {
		waiting = true
		s.updateSessionAuxFlags(rootID, sessionKey, session.SessionAuxFlagsPatch{AskUserWaiting: &waiting})
	}
}

// updateSessionAuxFlagsFromTaskPatch 把会话行的内容徽标 patch 落盘并广播。
// 任务行侧的对应写入已随 TaskAuxFlags 退役（G-WTQ）：worker ask 的真值源是
// pending_asks，任务错误只剩 last_error（见 updateTaskLastErrorForSession）。
func (s *AppContext) updateSessionAuxFlagsFromTaskPatch(rootID, sessionKey string, patch session.SessionAuxFlagsPatch) {
	s.updateSessionAuxFlags(rootID, sessionKey, patch)
}
