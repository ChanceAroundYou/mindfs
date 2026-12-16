package kanban

// router_settle_direct_reply：把卡在 pending/running 的直连回复结算掉，**不重开
// 一轮**。与 router_retry_direct 的分工是「这活还要不要干」—— retry_direct 是还
// 要干（它结算旧行 + 用原始留言重开），这一条是不用等了。
//
// 为什么必须有它：直连任务的收尾机检里有一条 no_live_reply，只要还有一条回复停在
// pending/running，收尾就被挡住（本机 live 库 6 条 blocked 里「还有回复在生成」
// 出现 6 次）。而 Router 手上唯一的动词是 retry_direct：它要求有来源留言的直连
// 监管块，completion_blocked 这类回合既没有那个块、也不能拿用户留言当锚点，于是
// 只能把情况写给用户等人工「终止」。
//
// 目标可以不点名：不给 activity_id 时解析本任务当前还活着的直连回复（最多一条，
// 多条时报错让模型点名）。这样 Router 不需要先从 brief 里挖出行 id 才能动手。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

func (e *routerToolEnv) settleDirectReplyTool() RouterToolSpec {
	return RouterToolSpec{
		Name: "router_settle_direct_reply",
		Description: "结算掉一条还停在 pending/running 的直连回复，不重开一轮。用于「不用再等它」的" +
			"场合：会话早停了、活早就交付了、或用户已经改口。与 router_retry_direct 的区别是后者会" +
			"用原始留言重开一轮。activity_id 不给时结算本任务当前那条活着的回复。" +
			"结算之后 no_live_reply 才会通过，收尾才能往下走。",
		Class: RouterToolWrite,
		InputSchema: objectSchema(map[string]any{
			"activity_id": map[string]any{"type": "string", "description": "可选；要结算的回复行 id"},
			"reason":      map[string]any{"type": "string", "description": "可选；写进系统行"},
		}, nil),
		Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				ActivityID string `json:"activity_id"`
				Reason     string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("invalid arguments: %w", err)
			}
			taskID := strings.TrimSpace(e.brief.Task.ID)
			activityID := strings.TrimSpace(args.ActivityID)
			if activityID == "" {
				resolved, err := e.onlyLiveDirectReply(ctx, taskID)
				if err != nil {
					return "", err
				}
				activityID = resolved
			} else if err := e.checkSettleTarget(ctx, taskID, activityID); err != nil {
				return "", err
			}
			return e.record(RouterAction{
				Kind:      RouterActionSettleDirectReply,
				NodeRunID: activityID,
				Reason:    strings.TrimSpace(args.Reason),
			})
		},
	}
}

// onlyLiveDirectReply 在本任务当前活着的直连回复里取唯一一条。多条时报错而不是
// 猜一条：结算错行会把还在跑的回复判死。
func (e *routerToolEnv) onlyLiveDirectReply(ctx context.Context, taskID string) (string, error) {
	live, err := NewActivityStore(e.store.db).ListLiveDirectReplies(ctx, taskID)
	if err != nil {
		return "", fmt.Errorf("读取还在生成的回复失败：%w", err)
	}
	switch len(live) {
	case 0:
		return "", fmt.Errorf("本任务没有还在生成的回复；不需要结算")
	case 1:
		return live[0].ID, nil
	default:
		ids := make([]string, 0, len(live))
		for _, reply := range live {
			ids = append(ids, reply.ID)
		}
		return "", fmt.Errorf("本任务有 %d 条还在生成的回复（%s），请点名 activity_id 再结算",
			len(live), strings.Join(ids, ", "))
	}
}

// checkSettleTarget 校验点名的行确实是本任务里还活着的直连回复。
func (e *routerToolEnv) checkSettleTarget(ctx context.Context, taskID, activityID string) error {
	activity, err := NewActivityStore(e.store.db).Get(ctx, activityID)
	if err != nil {
		return fmt.Errorf("回复 %s 读不到：%w", activityID, err)
	}
	if activity.TaskID != taskID {
		return fmt.Errorf("回复 %s 不属于本任务", activityID)
	}
	if activity.Type != ActivityTypeAgentReply {
		return fmt.Errorf("%s 不是 agent 回复，不能结算", activityID)
	}
	if activity.Status != ActivityStatusPending && activity.Status != ActivityStatusRunning {
		return fmt.Errorf("回复 %s 已经是 %s，不需要结算", activityID, activity.Status)
	}
	return nil
}