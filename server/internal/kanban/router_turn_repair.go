package kanban

import (
	"context"
	"fmt"
	"log"
	"time"
)

// 一次有限的自动修复：动作被校验拒掉时（形状、数据完整性、终态状态等），把校验
// 错误附在 brief 后面让模型重出一轮。只重跑一次；修不好就走原有拒绝路径，不再
// 追加回合。
const routerTurnRepairPrompt = `

上一轮给出的动作没有通过校验：%s
请重新给出这一轮的完整动作，不要重复被拒的组合。只调用工具，不要输出解释。`

type routerTurnRepair struct {
	result  RouterAgentResult
	actions []RouterAction
	latency int
}

// repairRejectedTurn 重跑一次 Router 回合并把新动作合成出来。工具只有记录
// 语义，修复回合使用独立 collector，不会重复落任何副作用。
func (rs *RouterService) repairRejectedTurn(
	ctx context.Context,
	config RouterConfig,
	promptHash string,
	brief *SituationBrief,
	decision *RouterDecision,
	cause error,
) (routerTurnRepair, bool) {
	if rs == nil || rs.service == nil || decision == nil || cause == nil {
		return routerTurnRepair{}, false
	}
	agent := rs.agent()
	if agent == nil {
		return routerTurnRepair{}, false
	}
	sessionKey := decision.RouterSessionKey
	if sessionKey == "" {
		sessionKey = rs.prepareSessionKey(ctx, agent, decision.RootID, decision.TaskID, config, promptHash)
	}
	timeout := config.TurnTimeout
	if timeout <= 0 {
		timeout = defaultRouterTurnTimeout
	}
	collector := newRouterTurnCollector(config)
	env := rs.newRouterToolEnv(brief, collector)
	started := time.Now()
	turnCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	log.Printf("[router] turn.repair task=%s decision=%s cause=%v", decision.TaskID, decision.ID, cause)
	result, err := agent.RunRouterTurn(turnCtx, RouterAgentRequest{
		RootID:                decision.RootID,
		TaskID:                decision.TaskID,
		SessionKey:            sessionKey,
		Agent:                 config.Agent,
		Model:                 config.Model,
		Effort:                config.Effort,
		Prompt:                decision.BriefJSON + fmt.Sprintf(routerTurnRepairPrompt, cause.Error()),
		DeveloperInstructions: RouterDeveloperInstructions(),
		PromptHash:            promptHash,
		Tools:                 env.tools(),
		ToolPolicy:            DefaultRouterToolPolicy(),
		Timeout:               timeout,
	})
	if err != nil {
		log.Printf("[router] turn.repair.error task=%s decision=%s err=%v", decision.TaskID, decision.ID, err)
		return routerTurnRepair{}, false
	}
	actions, _, synthErr := synthesizeActions(collector.snapshot(), result.FinalText)
	if synthErr != nil {
		log.Printf("[router] turn.repair.synthesize task=%s decision=%s err=%v", decision.TaskID, decision.ID, synthErr)
		return routerTurnRepair{}, false
	}
	return routerTurnRepair{
		result:  result,
		actions: actions,
		latency: int(time.Since(started).Milliseconds()),
	}, true
}

// mergeRepairedRouterResult 把修复回合的用量合并进原回合，保留原会话与文本
// （修复回合通常沿用同一会话；只有它带回新值时覆盖）。
func mergeRepairedRouterResult(base, repaired RouterAgentResult) RouterAgentResult {
	base.Meta.PromptTokens += repaired.Meta.PromptTokens
	base.Meta.CompletionTokens += repaired.Meta.CompletionTokens
	if repaired.SessionKey != "" {
		base.SessionKey = repaired.SessionKey
	}
	if repaired.FinalText != "" {
		base.FinalText = repaired.FinalText
	}
	return base
}
