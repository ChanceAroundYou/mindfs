package kanban

// 回合级动作闸门。从 router_tools.go 拆出来（硬线 500）。
// startup_reconcile 的动作放行表已按 2026-12-17 重设计裁决移除（流程白名单
// 不再限制 Router 的流程选择）；这里只保留转录证据门。

import (
	"errors"
)

// rejectTurnGatedActions 拒掉整轮不成立的断言：没有转录证据时的「已读会话」。
func rejectTurnGatedActions(brief *SituationBrief, actions []RouterAction) error {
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
