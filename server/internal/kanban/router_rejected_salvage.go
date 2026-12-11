package kanban

import (
	"context"
	"log"
	"strconv"
	"strings"
)

// 校验失败时的文字保留（S2）。
//
// 整轮 rejected 的判断没错：半套动作比没有动作更危险，执行/监管类动作必须一起
// 拒。但**纯文本**没有副作用 —— 模型写下的结论完全可以留下。线上 5 条
// `ask_user must be the only action` 全是没有来源留言的结算回合，用户侧因此零可见：
// 模型写得再准也跟着动作一起消失。
//
// 调用边界：所有被拒回合都调这里。用户留言回合复用同步占位写回复（占位就是用户
// 刚看到的那条「正在想」），没有占位的结算/运行期回合把 say 当独立新回复。两条
// 路径都**不再回落旧路径** —— 旧路径会让 recommender 从留言里挑一个 workflow
// 静默改派，把用户的「待审核」变成一次未计划的执行。

// shouldSalvageRejectedTurn 记录历史判据，现在对所有被拒回合都成立：拒绝不再
// 回落旧路径，用户留言、结算和运行期事件一律只保留纯文本结论，其余动作不执行。
func shouldSalvageRejectedTurn(decision *RouterDecision) bool {
	return decision != nil
}

// salvageRejectedTurnText 把被整轮拒绝的决策里那段纯文本 say 按正常回复应用，
// 再写一条确定 ID 的系统说明解释「为什么这一轮只留下结论」。
//
// 用户留言回合直接把 say 写回同步占位，不经过 ClaimAppliedSeq（决策是 rejected，
// 没有可推进的应用游标）；其余回合仍走 ApplyRouteActions，可见回复、purpose
// 归属、任务摘要所有权都沿用既有语义。
func (rs *RouterService) salvageRejectedTurnText(
	ctx context.Context,
	decision *RouterDecision,
	actions []RouterAction,
	reason string,
) {
	if rs == nil || rs.service == nil || decision == nil {
		return
	}
	say, salvaged := salvagedRejectedSay(actions)
	svc, err := rs.service.ActivityServiceForRoot(rs.rootID)
	if err != nil {
		log.Printf("[router] reject.salvage.unavailable id=%s task=%s err=%v", decision.ID, decision.TaskID, err)
		return
	}
	userTurn := decision.TriggerKind == RouterTriggerUserMessage
	if salvaged {
		if userTurn {
			if err := svc.applySalvagedUserSay(ctx, decision, say, reason); err != nil {
				log.Printf("[router] reject.salvage.apply.error id=%s task=%s err=%v", decision.ID, decision.TaskID, err)
			}
		} else {
			// 副本：落库的仍是整轮 rejected 的原始动作，救回的只有这一条 say。
			// 没有占位可复用，这条 say 是独立的新回复，不该改写别人的行。
			rescue := *decision
			rescue.Actions = []RouterAction{say}
			rescue.UserActivityID = ""
			rescue.PlaceholderActivityID = ""
			if err := svc.ApplyRouteActions(ctx, &rescue); err != nil {
				log.Printf("[router] reject.salvage.apply.error id=%s task=%s err=%v", decision.ID, decision.TaskID, err)
			}
		}
	} else if userTurn {
		// 没有可保留的正文时也必须收口同步占位，否则用户只看到一条永不结束的
		// 「正在想」。拒绝原因会写进占位摘要，配合下面的系统说明一起可见。
		if err := svc.failUnusedRoutePlaceholder(ctx, decision, rejectedTurnPlaceholderReason(reason)); err != nil {
			log.Printf("[router] reject.salvage.placeholder.error id=%s task=%s err=%v", decision.ID, decision.TaskID, err)
		}
	}
	if err := svc.recordRejectedTurnNotice(ctx, decision, salvagedRejectedSeq(actions), reason, salvaged); err != nil {
		log.Printf("[router] reject.salvage.notice.error id=%s task=%s err=%v", decision.ID, decision.TaskID, err)
	}
}

// applySalvagedUserSay 把被拒回合里保留下来的 say 写回这一轮的同步占位。
// 不走 ApplyRouteActions：rejected 决策没有 applying 游标，ClaimAppliedSeq 必然
// 不命中，动作会被整条跳过。applyRouteSay 自己负责复用占位、purpose 归属和任务
// 摘要；最后无论如何都关掉仍然空着的占位。
func (s *ActivityService) applySalvagedUserSay(
	ctx context.Context,
	decision *RouterDecision,
	action RouterAction,
	reason string,
) error {
	task, err := s.tasks.GetTask(ctx, decision.TaskID)
	if err != nil {
		return err
	}
	var userAct *TaskActivity
	if id := strings.TrimSpace(decision.UserActivityID); id != "" {
		if act, getErr := s.activities.Get(ctx, id); getErr == nil {
			userAct = act
		}
	}
	state := &routeApplyState{settleSummarySeq: -1}
	if id := strings.TrimSpace(decision.PlaceholderActivityID); id != "" {
		if act, getErr := s.activities.Get(ctx, id); getErr == nil {
			state.placeholder = act
		}
	}
	if err := s.applyRouteSay(ctx, decision, task, userAct, state, action); err != nil {
		_ = s.failUnusedRoutePlaceholder(ctx, decision, rejectedTurnPlaceholderReason(reason))
		return err
	}
	return s.failUnusedRoutePlaceholder(ctx, decision, rejectedTurnPlaceholderReason(reason))
}

func rejectedTurnPlaceholderReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "Router 拒绝了这一轮动作；本轮没有执行任何动作，也没有启动 workflow。"
	}
	return "Router 拒绝了这一轮动作：" + reason + "；本轮没有执行任何动作，也没有启动 workflow。"
}

// salvagedRejectedSay 挑出可以保留的那条纯文本：只看 say，正文非空且不超单条
// 上限（正是超限被拒时不能再把它原样塞回去）。多条时取最后一条 —— 模型习惯把
// 结论写在最后。
//
// 救回的那条一律按 summary 应用（S2 的批准口径）：同一决策里带执行/监管动作时
// 模型写下的 say 通常就是这一轮的结论，而 progress/chat 只进流、不承担摘要所有权，
// 卡片会继续停在节点原文上。按 summary 落库后它既进可见流，也覆盖任务摘要。
func salvagedRejectedSay(actions []RouterAction) (RouterAction, bool) {
	var picked RouterAction
	found := false
	for _, action := range actions {
		if action.Kind != RouterActionSay {
			continue
		}
		if strings.TrimSpace(action.Body) == "" || len(action.Body) > routerActionBodyMaxBytes {
			continue
		}
		picked = action
		found = true
	}
	if found {
		picked.Purpose = "summary"
	}
	return picked, found
}

// salvagedRejectedSeq 是拒绝说明挂的序号：取第一个非 say 动作（真正被拒的那条），
// 没有就落到 0。ID 由决策 + 序号确定，重放只命中同一行。
func salvagedRejectedSeq(actions []RouterAction) int {
	for _, action := range actions {
		if action.Kind != RouterActionSay {
			return action.Seq
		}
	}
	return 0
}

// recordRejectedTurnNotice 写一条可见系统说明。没有它，整轮 rejected 在用户侧
// 只剩「什么都没发生」—— 现场 5 条决策就是这样，日志里有原因、界面上零变化。
func (s *ActivityService) recordRejectedTurnNotice(
	ctx context.Context,
	decision *RouterDecision,
	seq int,
	reason string,
	salvaged bool,
) error {
	if s == nil || s.activities == nil || decision == nil {
		return nil
	}
	act := &TaskActivity{
		ID:     "route-rejected:" + decision.ID + ":" + strconv.Itoa(seq),
		TaskID: decision.TaskID, RootID: decision.RootID,
		Type: ActivityTypeAttention, Author: "system", Role: "system",
		Status: ActivityStatusCompleted,
		// 已经自动修复过一次仍未通过：留一条中性说明，进诊断层而不是要人处理
		// 的红色提醒。模型写下的结论若可救回会另有回复，用户不需要为此动手。
		Severity: ActivitySeverityInfo,
		Class:    ActivityClassDiagnostic,
		Body:     rejectedTurnNoticeBody(reason, salvaged),
	}
	created, err := s.activities.InsertOrIgnore(ctx, act)
	if err != nil {
		return err
	}
	if created {
		s.broadcastCreated(act)
	}
	return nil
}

func rejectedTurnNoticeBody(reason string, salvaged bool) string {
	var b strings.Builder
	b.WriteString("这一轮决策没有整轮执行：")
	b.WriteString(reason)
	b.WriteString("。有副作用的动作一个都没有执行，也没有改用其他 workflow")
	if salvaged {
		b.WriteString("；模型已经写下的结论单独保留在上面那条回复里")
	} else {
		b.WriteString("；这一轮也没有可保留的纯文本结论")
	}
	b.WriteString("。这一轮已经自动重试过一次；若后续仍没有进展，可以在任务里说一句，或让 Router 用提问卡征得你的意见。")
	return b.String()
}
