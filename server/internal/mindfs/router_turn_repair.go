package mindfs

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// 一次有限的自动修复：动作被校验拒掉时（形状、数据完整性、终态状态等），
// 在持久会话里补一条修复指令让模型重出一轮。只重跑一次；修不好就走原有
// 拒绝路径，不再追加回合。
const routerTurnRepairPromptPrefix = "上一轮给出的动作没有通过校验："

const routerTurnRepairPrompt = routerTurnRepairPromptPrefix + "%s\n请重新给出这一轮的完整动作，不要重复被拒的组合。只调用工具，不要输出解释。"

type routerTurnRepair struct {
	result  RouterAgentResult
	actions []RouterAction
	latency int
}

// RouterTurnIsInternalPrompt 判断一段 Router 会话 user 回合文本是不是内部提示
// （事件通知 / 校验修复指令）而非用户对话。转录端（GET
// /api/tasks/{id}/router-session/transcript）用它给 turn 标 kind，前端据此
// 隐藏系统提示、只展示真实对话。提示形状知识留在本包。
func RouterTurnIsInternalPrompt(text string) bool {
	return strings.HasPrefix(text, "【事件通知】") ||
		strings.HasPrefix(text, routerTurnRepairPromptPrefix)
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
	if rs == nil || !rs.legacyModelForTest {
		return routerTurnRepair{}, false
	}
	if rs == nil || rs.service == nil || brief == nil || decision == nil || cause == nil {
		return routerTurnRepair{}, false
	}
	agent := rs.agent()
	if agent == nil {
		return routerTurnRepair{}, false
	}
	sessionKey := decision.RouterSessionKey
	prompt := fmt.Sprintf(routerTurnRepairPrompt, cause.Error())
	instructions := RouterDeveloperInstructions()
	if config.ephemeralTaskRouter() {
		// 新线程没有上一轮的输入。沿用原封套的输入与背景分离，保留修复前缀供转录识别。
		sessionKey = ""
		original := renderTaskTurnMessage(brief, true, time.Time{}, true)
		content, developer, _, err := SplitRouterPromptForRuntime(original, instructions)
		if err != nil {
			log.Printf("[router] turn.repair.prompt.error task=%s err=%v", decision.TaskID, err)
			return routerTurnRepair{}, false
		}
		instructions = developer
		prompt += "\n\n" + brief.RecoveredContext + content
	} else if sessionKey == "" {
		sessionKey = rs.prepareSessionKey(ctx, agent, decision.RootID, decision.TaskID, config, promptHash)
	}
	timeout := config.TurnTimeout
	if timeout <= 0 {
		timeout = defaultRouterTurnTimeout
	}
	collector := newRouterTurnCollector(config)
	configureRouterTurnScopeFromBrief(collector, brief, true)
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
		Prompt:                prompt,
		DeveloperInstructions: instructions,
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
