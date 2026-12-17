package kanban

// 回合级动作闸门。从 router_tools.go 拆出来（硬线 500）：这两道门看的是
// 「这一回合是什么触发 / 有没有转录证据」，与逐动作的预算和互斥判定是两件事。

import (
	"errors"
	"fmt"
)

// rejectTurnGatedActions 拒掉整轮不成立的动作组合：启动对账回合里的重操作，
// 以及没有转录证据时的「已读会话」断言。
func rejectTurnGatedActions(brief *SituationBrief, actions []RouterAction) error {
	// startup_reconcile 允许 restore_node：这是运维/Router 修正的权限，
	// 让 Router 在启动对账回合也能自主恢复被错误标记的节点。
	// 其他执行动作仍禁止（retry_node / cancel_node / resume_run 等），
	// 避免在启动对账时执行未经充分评估的重操作。
	if brief != nil && brief.Trigger.Kind == RouterTriggerStartup {
		for _, action := range actions {
			switch action.Kind {
			case RouterActionSay, RouterActionNotifyUser, RouterActionSilent, RouterActionRestoreNode:
				// 允许
			default:
				return fmt.Errorf("%s is not allowed in startup_reconcile (only restore_node is allowed)", action.Kind)
			}
		}
	}
	// 证据门：本回合没有转录证据（brief 未注入进度、也没调过 read 工具）时，
	// says/notify 不许声称「已读会话/确认进度」。#78 两条编造断言都死在这里。
	if !transcriptEvidence(brief) {
		for _, action := range actions {
			if (action.Kind == RouterActionSay || action.Kind == RouterActionNotifyUser) &&
				assertsTranscriptRead(action.Body) {
				return errors.New("say/notify_user asserts a transcript read but this turn has no transcript evidence " +
					"(call router_read_node_session first, or drop the claim)")
			}
		}
	}
	return nil
}
