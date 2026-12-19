package kanban

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// isQuestionCloseAction 判断一个 ask_user 动作是不是「关掉开着的卡」分支：
// 带非空答案且绑定了具体卡片 ID。发新卡分支（只有 question/options）
// 不是关卡。
func isQuestionCloseAction(action RouterAction) bool {
	if action.Kind != RouterActionAskUser {
		return false
	}
	for _, answer := range action.Answers {
		if strings.TrimSpace(answer) != "" {
			return true
		}
	}
	return false
}

// validateAskUserActionShape 校验 ask_user 两分支的载荷形状：
//   - 关卡分支（Answers 非空）：答案非空、AnsweredCardID 非空且等于
//     brief.PendingQuestion.ActivityID；不能再同时带 question/options（发卡与关卡混载）。
//   - 发新卡分支：question 非空（Options 可空，自由文本提问）。
func validateAskUserActionShape(brief *SituationBrief, action RouterAction) error {
	hasAnswers := false
	for _, answer := range action.Answers {
		if strings.TrimSpace(answer) != "" {
			hasAnswers = true
			break
		}
	}
	if hasAnswers {
		cardID := strings.TrimSpace(action.AnsweredCardID)
		if cardID == "" {
			return errors.New("ask_user answers require answered_card_id")
		}
		if brief == nil || brief.PendingQuestion == nil || brief.PendingQuestion.ActivityID != cardID {
			return fmt.Errorf("ask_user answers target %s which is not the pending question in this turn", cardID)
		}
		if strings.TrimSpace(action.Question) != "" || len(action.Options) > 0 {
			return errors.New("ask_user cannot mix a new question with answers to the pending question")
		}
		return nil
	}
	if strings.TrimSpace(action.Question) == "" {
		return errors.New("ask_user question required")
	}
	return nil
}

// 一轮决策里 ask_user 与其它动作的组合规则，以及应用前的顺序归一。
//
// 从 router_tools.go 拆出（硬线 500）：那里只保留 dispatch，判定与归一住这里。

// validateSingleTurnAction 校验「必须独占」的动作与同轮其它动作的组合。
//
// 历史上 ask_user / silent 都只能是这一轮唯一的动作，而 router_prompt.md 规则 18
// 又要求「出现待用户拍板的事项就同轮 router_ask_user」—— 两条规则自相矛盾：模型
// 按规则 18 写了 summary + ask_user，被校验整轮 rejected，用户侧零可见（线上 5 条
// 决策全是 `ask_user must be the only action`，task_79ce7b7a / task_7280e0df）。
//
// 产品意图是 say 写结论、ask 写选择题，所以提问允许带**一个** say；silent 仍必须
// 独占，任何「提问 + 执行/监管动作」的组合仍然整轮拒绝 —— 半套动作比没有动作更
// 危险（例如 ask 之后紧跟 run_workflow，用户以为只是在回答问题）。同轮的 silent
// 在 normalizeRouterActionOrder 里就被丢弃（它只是模型的修饰语），这里的 silent
// 独占规则是绕过归一直接调用时的兜底。
//
// 例外：ask_user 的关卡分支（Answers 非空、AnsweredCardID 指向 brief 开着的那张
// 卡）回答的是已经存在的问题、不是新提问——它必须能与执行/监管动作同轮（#77：
// 主控代答后立刻收口，卡若不关就被任务收口带过）。关卡动作走
// validateSingleTurnAction 放行；发新卡分支维持原口径。
func validateSingleTurnAction(actions []RouterAction, kind RouterActionKind) error {
	if len(actions) == 1 {
		return nil
	}
	if kind != RouterActionAskUser {
		return fmt.Errorf("%s must be the only action", kind)
	}
	// 关卡分支：本轮全部 ask_user 都是在答开着的卡，则不限制组合。
	closesCard := true
	for _, action := range actions {
		if action.Kind == RouterActionAskUser && !isQuestionCloseAction(action) {
			closesCard = false
		}
	}
	if closesCard {
		return nil
	}
	says, asks := 0, 0
	for _, action := range actions {
		switch action.Kind {
		case RouterActionAskUser:
			asks++
		case RouterActionSay:
			says++
		case RouterActionRenameTask:
			// 命名是元数据，不占执行/提问的口径。
		default:
			return fmt.Errorf("%s can only be combined with one say, not %s", kind, action.Kind)
		}
	}
	if asks != 1 {
		return fmt.Errorf("%s must appear once per turn", kind)
	}
	if says > 1 {
		return fmt.Errorf("%s can only be combined with one say", kind)
	}
	return nil
}

// normalizeRouterActionOrder 把一轮收集到的动作归一到应用顺序：
//
//  1. silent 只在独占一轮时才是决策。模型常把它当「不用另写回复」的修饰语，与
//     message_agent / ask_user / say 同轮调用；旧行为是校验整轮拒绝，提问卡和
//     转交一起丢掉，用户侧零可见，只能等下一轮触发重跑（2026-11-26
//     task_d404e3fb7465e26e：say+silent+ask_user 被拒，router 自查后说
//     「上一轮的提问卡没成功送达」）。丢弃 silent 不损失任何用户可见输出，真正
//     的动作必须留下；多个 silent 也只保留一个。
//  2. say 在前、ask_user 在后，并按新顺序重排 Seq。应用层按 Seq 升序取占位回复
//     （routeApplyState.take）：ask_user 排在前面会先占走同步占位，结论只能另起
//     一条，用户看到「问题在前、解释在后」。同理，任何与 say 同轮的执行/监管动作
//     都排到 say 之后：用户的顺序必须是「Router 先说明怎么走，再真的开工」，
//     模型按工具调用顺序写反了也不能变成「先派发、后解释」。
//
// 归一必须放在校验之前 —— validateRouterActions 要求 action.Seq == index，落库、
// 广播与 ClaimAppliedSeq 因此看到同一份顺序。
func normalizeRouterActionOrder(actions []RouterAction) []RouterAction {
	if len(actions) == 0 {
		return actions
	}
	hasOther := false
	for _, action := range actions {
		if action.Kind != RouterActionSilent {
			hasOther = true
			break
		}
	}
	out := make([]RouterAction, 0, len(actions))
	if !hasOther {
		// 全是 silent：保留一个，理由字段随它一起留下。
		out = append(out, actions[0])
	} else {
		for _, action := range actions {
			if action.Kind == RouterActionSilent {
				continue
			}
			out = append(out, action)
		}
	}
	out = dedupeRouterActions(out)
	if len(out) >= 2 {
		hasAskCard := false   // 发新卡 → say 在前、提问在后（原口径）
		hasCloseCard := false // 关卡分支 → 关卡在前，推进在后（先答再开工）
		for _, action := range out {
			if action.Kind != RouterActionAskUser {
				continue
			}
			if isQuestionCloseAction(action) {
				hasCloseCard = true
			} else {
				hasAskCard = true
			}
		}
		if hasAskCard || hasCloseCard {
			reordered := make([]RouterAction, 0, len(out))
			if hasAskCard {
				for _, action := range out {
					if action.Kind != RouterActionAskUser {
						reordered = append(reordered, action)
					}
				}
				for _, action := range out {
					if action.Kind == RouterActionAskUser {
						reordered = append(reordered, action)
					}
				}
			} else {
				for _, action := range out {
					if isQuestionCloseAction(action) {
						reordered = append(reordered, action)
					}
				}
				for _, action := range out {
					if !isQuestionCloseAction(action) {
						reordered = append(reordered, action)
					}
				}
			}
			out = reordered
		}
	}
	// 与 say 同轮的其它动作排到 say 之后：开场白必须先于执行/监管落库。
	if len(out) >= 2 {
		hasSay := false
		for _, action := range out {
			if action.Kind == RouterActionSay {
				hasSay = true
				break
			}
		}
		if hasSay {
			reordered := make([]RouterAction, 0, len(out))
			for _, action := range out {
				if action.Kind == RouterActionSay {
					reordered = append(reordered, action)
				}
			}
			for _, action := range out {
				if action.Kind != RouterActionSay {
					reordered = append(reordered, action)
				}
			}
			out = reordered
		}
	}
	for index := range out {
		out[index].Seq = index
	}
	return out
}

// routerActionIdentityKey 返回动作的规范化身份，忽略随收集顺序变化的 Seq。
// 保留原始字段内容：目标、正文或参数不同的动作不会得到同一个 key。
func routerActionIdentityKey(action RouterAction) (string, bool) {
	action.Seq = 0
	raw, err := json.Marshal(action)
	if err != nil {
		return "", false
	}
	return string(raw), true
}

func dedupeRouterActions(actions []RouterAction) []RouterAction {
	if len(actions) < 2 {
		return actions
	}
	seen := make(map[string]struct{}, len(actions))
	out := make([]RouterAction, 0, len(actions))
	for _, action := range actions {
		key, ok := routerActionIdentityKey(action)
		if !ok {
			out = append(out, action)
			continue
		}
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, action)
	}
	return out
}
