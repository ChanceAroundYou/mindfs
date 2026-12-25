package kanban

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
)

// 回合失败的收尾：保留已记录的动作、把失败写成可见终态，绝不自动回落 Worker。
//
// 2026-11-19 线上事故（看板任务 #86）：Router 回合的 90s 死线包住了
// usecase.SendMessage 的**回合后落库**，于是 persistTurnBlocks 在已取消的 ctx
// 上失败，整轮被判 fallback。而模型其实早已把 router_ask_user 调完、工具已返回
// {"status":"recorded"} —— 已经发生的决定被整轮丢弃，用户什么也看不到，旧路径
// 还另起了一条 Run。写工具返回 recorded 就是已发生的事实，后置失败不能把它抹掉。
//
// S4 起 Router 是唯一留言入口：模型失败、超时或恢复中断都只把本轮落成 failed，
// 失败原因写进可见占位与系统提示行，等用户重新发送恢复；不再把留言交给 Worker。

// finishTurnFailure 是 runRouterTurn 的错误分支：先尝试救回已记录的动作；
// 救不回来或超时都落成可见失败，不再回落旧路径。
func (rs *RouterService) finishTurnFailure(
	ctx context.Context,
	config RouterConfig,
	decision *RouterDecision,
	brief *SituationBrief,
	actions []RouterAction,
	cause error,
	started time.Time,
	routeMode bool,
) {
	if decision == nil {
		return
	}
	if routeMode && len(actions) > 0 {
		salvaged, salvageErr := rs.salvageRouteActions(config, decision, brief, actions, cause, started)
		if salvaged {
			return
		}
		if salvageErr != nil {
			cause = errors.Join(cause, salvageErr)
		}
	}
	rs.finishModelFailure(ctx, config, decision, started, cause, routeMode)
}

// salvageRouteActions 把回合失败前已经记录的动作按正常 route 路径应用。
//
// 校验必须照旧：记下来的动作同样可能非法（例如活动节点在回合中途消失），这时
// 不能硬应用，交回失败收尾写可见终态（而不是 Worker 回落）。应用本身用独立 ctx
// —— 回合的死线已经过去，落库不该再受它影响。
func (rs *RouterService) salvageRouteActions(
	config RouterConfig,
	decision *RouterDecision,
	brief *SituationBrief,
	actions []RouterAction,
	cause error,
	started time.Time,
) (bool, error) {
	validate := func(actions []RouterAction) error {
		if validationErr := validateRouterActions(brief, actions, config); validationErr != nil {
			log.Printf("[router] salvage.rejected task=%s decision=%s actions=%d err=%v",
				decision.TaskID, decision.ID, len(actions), validationErr)
			return fmt.Errorf("salvaged actions rejected: %w", validationErr)
		}
		return nil
	}
	// 先校验已记录动作，再由补答记账；非法动作被拒时不留下未应用的补答记录。
	if err := validate(actions); err != nil {
		return false, err
	}
	if isRouterTurnTimeout(cause) {
		actions = rs.supplementTimeoutReplyActions(context.Background(), decision, brief, actions)
		if err := validate(actions); err != nil {
			return false, err
		}
	}
	ctx := context.Background()
	latency := int(time.Since(started).Milliseconds())
	note := "router turn did not finish (" + cause.Error() + "); applied " +
		strconv.Itoa(len(actions)) + " actions recorded before the failure"
	if err := rs.store.UpdateDecisionResult(ctx, decision.ID, RouterDecisionApplying, actions,
		decision.RouterSessionKey, RouterAgreementNoRouter, "", latency, 0, 0); err != nil {
		log.Printf("[router] salvage.decision.update.error id=%s err=%v", decision.ID, err)
	}
	decision.Actions = actions
	decision.Status = RouterDecisionApplying
	decision.Error = ""
	decision.LatencyMS = latency
	rs.broadcast(decision)

	if err := rs.applyRoute(ctx, decision); err != nil {
		log.Printf("[router] salvage.apply.error id=%s task=%s err=%v", decision.ID, decision.TaskID, err)
		decision.Error = err.Error()
		decision.Status = RouterDecisionFailed
		rs.failRoutePlaceholder(ctx, decision, "Router 已记录的动作应用失败，这一轮未完成："+err.Error())
		if isRouterTurnTimeout(cause) {
			rs.notifyRouterTurnTimeout(config, decision, len(actions))
		} else {
			rs.notifyRouterTurnFailure(decision, "已记录的动作应用失败："+err.Error())
		}
		if markErr := rs.store.MarkDecisionStatus(ctx, decision.ID, RouterDecisionFailed, err.Error()); markErr != nil {
			log.Printf("[router] salvage.status.error id=%s err=%v", decision.ID, markErr)
		}
		rs.broadcast(decision)
		return true, nil
	}
	if err := rs.store.MarkDecisionStatus(ctx, decision.ID, RouterDecisionApplied, note); err != nil {
		log.Printf("[router] salvage.status.error id=%s err=%v", decision.ID, err)
	}
	decision.Status = RouterDecisionApplied
	decision.Error = note
	rs.broadcast(decision)
	log.Printf("[router] salvaged task=%s decision=%s actions=%d kinds=%s latency_ms=%d cause=%s",
		decision.TaskID, decision.ID, len(actions), routerActionKinds(actions), latency, cause)
	// 告知行只说「超时」：救回本身与失败原因无关，CLI 崩溃也会救回动作，
	// 但写成「超过 90 秒」就是假消息。
	if isRouterTurnTimeout(cause) {
		rs.notifyRouterTurnTimeout(config, decision, len(actions))
	}
	return true, nil
}

// failRoutePlaceholder settles the pending user-message placeholder when a turn
// ends without applying actions. Without it a rejected or timed-out turn leaves
// a "thinking" row that never finishes.
//
// 兼容（旧运行时）：新运行时没有占位行（PlaceholderActivityID 为空），本函数
// 对它是 no-op；失败原因由决策的 error 字段携带。
func (rs *RouterService) failRoutePlaceholder(ctx context.Context, decision *RouterDecision, reason string) {
	if rs == nil || rs.service == nil || decision == nil {
		return
	}
	svc, err := rs.service.ActivityServiceForRoot(rs.rootID)
	if err != nil {
		log.Printf("[router] placeholder.fail.error task=%s decision=%s err=%v", decision.TaskID, decision.ID, err)
		return
	}
	if err := svc.failUnusedRoutePlaceholder(ctx, decision, reason); err != nil {
		log.Printf("[router] placeholder.fail.error task=%s decision=%s err=%v", decision.TaskID, decision.ID, err)
	}
}

// noteRouterTurnEvent 把 Router 回合的用户可见系统说明落成结构化事件
// （task_events）。task_activities 退役后不再写活动行、也不再播 activity 帧；
// 确定性事件 ID 去重（AddEventOnce），重放/重启不会写出第二条事件。
func (rs *RouterService) noteRouterTurnEvent(ctx context.Context, decision *RouterDecision, id, body, severity string) {
	store := rs.taskStore()
	if store == nil || decision == nil {
		return
	}
	payload := map[string]any{"notice_id": id, "body": body}
	if severity != "" {
		payload["severity"] = severity
	}
	if _, err := store.AddEventOnce(ctx, TaskEvent{
		ID:        id,
		TaskID:    decision.TaskID,
		Type:      TaskEventRouterNote,
		Payload:   eventPayload(payload),
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		log.Printf("[router] turn.notice.error task=%s decision=%s err=%v", decision.TaskID, decision.ID, err)
	}
}

// notifyRouterTurnTimeout 落一条用户可见的系统说明：调度回合超时了。
//
// 没有这一条，线上表现只是「90 秒后突然出现一条旧路径回复」，用户无法分辨是
// Router 超时、模型故意沉默，还是自己的话被吞了。ID 由决策派生，重放/重启不会
// 写出第二条事件（AddEventOnce）。
func (rs *RouterService) notifyRouterTurnTimeout(config RouterConfig, decision *RouterDecision, salvaged int) {
	if rs == nil || rs.service == nil || decision == nil {
		return
	}
	timeout := config.TurnTimeout
	if timeout <= 0 {
		timeout = defaultRouterTurnTimeout
	}
	seconds := int(timeout.Seconds())
	var body string
	if salvaged > 0 {
		body = fmt.Sprintf("调度回合超过 %d 秒未完成，已保留并执行此前记录的 %d 个动作；其余决策未能执行。", seconds, salvaged)
	} else {
		body = fmt.Sprintf("调度回合超过 %d 秒未完成；这一轮没有自动改走 Worker，也没有执行未经确认的动作，请重新发送留言恢复。", seconds)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// 超时且没有自动改走其它路径：这一轮就是失败，标 warning 提醒用户重发。
	rs.noteRouterTurnEvent(ctx, decision, "router-turn-timeout:"+decision.ID, body, ActivitySeverityWarning)
}

// isRouterTurnTimeout 区分「回合超时」与其它失败。SendMessage 用 %w 包装了落库
// 错误，errors.Is 能穿过去；字符串兜底只防上游有人把错误又拼成新错误。
func isRouterTurnTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return strings.Contains(err.Error(), "deadline exceeded")
}

// notifyRouterTurnFailure 落一条用户可见的系统说明：Router 本轮失败且没有自动
// 回落 Worker。ID 由决策派生，重放/重启不会写出第二条事件（AddEventOnce）。
func (rs *RouterService) notifyRouterTurnFailure(decision *RouterDecision, cause string) {
	if rs == nil || rs.service == nil || decision == nil {
		return
	}
	cause = strings.TrimSpace(cause)
	if cause == "" {
		cause = "router turn failed"
	}
	body := "Router 本轮未能完成：" + cause + "。没有自动改走 Worker，也没有执行未经确认的动作；可以重新发送留言恢复。"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rs.noteRouterTurnEvent(ctx, decision, "router-turn-failed:"+decision.ID, body, ActivitySeverityWarning)
}

// finishModelFailure 把模型失败（brief 构建、agent 不可用、模型报错、空回合）
// 落成终态 failed，并在 apply 模式下把占位回复与系统提示行写成可见结果。
// 这一路径不调用旧路径，不会自动 fallback 到 Worker。
func (rs *RouterService) finishModelFailure(
	ctx context.Context,
	config RouterConfig,
	decision *RouterDecision,
	started time.Time,
	cause error,
	applyMode bool,
) {
	if decision == nil {
		return
	}
	if cause == nil {
		cause = errors.New("router turn failed")
	}
	errText := cause.Error()
	if applyMode {
		if isRouterTurnTimeout(cause) {
			rs.failRoutePlaceholder(ctx, decision, "Router 回合超时，这一轮没有执行")
			rs.notifyRouterTurnTimeout(config, decision, 0)
		} else {
			rs.failRoutePlaceholder(ctx, decision, "Router 模型失败，这一轮没有执行："+errText)
			rs.notifyRouterTurnFailure(decision, errText)
		}
	}
	rs.persistFailedDecision(ctx, decision, started, errText, applyMode)
}

// persistFailedDecision 把 failed 终态写入决策表并广播。可见副作用由调用方
// 先落定，这样等待决策终态的观察者不会看到「failed 但占位回复仍 pending」。
func (rs *RouterService) persistFailedDecision(
	ctx context.Context,
	decision *RouterDecision,
	started time.Time,
	errText string,
	applyMode bool,
) {
	if strings.TrimSpace(decision.BriefJSON) == "" {
		decision.BriefJSON = "{}"
	}
	latency := int(time.Since(started).Milliseconds())
	if rs.store != nil {
		if err := rs.store.InsertDecision(ctx, decision); err != nil && !errors.Is(err, ErrRouterDecisionExists) {
			log.Printf("[router] decision.insert.error id=%s err=%v", decision.ID, err)
		} else if err := rs.store.UpdateDecisionResult(ctx, decision.ID, RouterDecisionFailed, nil, "",
			RouterAgreementUnknown, errText, latency, 0, 0); err != nil {
			log.Printf("[router] decision.failed.error id=%s err=%v", decision.ID, err)
		}
	}
	decision.Status = RouterDecisionFailed
	decision.Error = errText
	decision.Agreement = RouterAgreementUnknown
	decision.LatencyMS = latency
	log.Printf("[router] failed task=%s decision=%s latency_ms=%d apply_mode=%v cause=%s",
		decision.TaskID, decision.ID, latency, applyMode, errText)
	rs.broadcast(decision)
}

// finalizeRecoveredFailures 为启动恢复标成 failed 的决策补上可见结果：失败占位
// 与系统提示行。恢复只落失败终态，不自动 fallback 到 Worker；用户可重新发送，
// 下一次留言会正常进入 Router 回合。
func (rs *RouterService) finalizeRecoveredFailures(ctx context.Context, reason string) {
	if rs == nil || rs.store == nil || rs.store.db == nil {
		return
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return
	}
	rows, err := rs.store.db.QueryContext(ctx,
		`SELECT `+routerDecisionColumns+` FROM router_decisions WHERE root_id = ? AND status = ? AND error = ?`,
		rs.rootID, string(RouterDecisionFailed), reason)
	if err != nil {
		log.Printf("[router] recover.notice.query.error root=%s err=%v", rs.rootID, err)
		return
	}
	var failed []*RouterDecision
	for rows.Next() {
		decision, scanErr := scanRouterDecision(rows)
		if scanErr != nil {
			log.Printf("[router] recover.notice.scan.error root=%s err=%v", rs.rootID, scanErr)
			continue
		}
		failed = append(failed, decision)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		log.Printf("[router] recover.notice.rows.error root=%s err=%v", rs.rootID, rowsErr)
	}
	_ = rows.Close()
	for _, decision := range failed {
		rs.failRoutePlaceholder(ctx, decision, "Router 上一轮在应用决策时被中断，这一轮没有执行："+reason)
		rs.notifyRouterTurnFailure(decision, "上一轮在应用决策时被中断（"+reason+"）")
	}
}
