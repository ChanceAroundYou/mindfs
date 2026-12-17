package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
)

// closePendingQuestionByCoveringBody 是 dispatch 前的兜底关卡：任务里有
// 开着的 Router 提问卡、且这条普通留言正文覆盖了某个 option 的完整文本
// （选项原文不少于 8 个 rune，防止短共同词误命中）时，按 user 关卡留痕。
// 失败只记日志不挡派发——兜底是增益不是准入，Router brief 的
// PendingQuestion 仍会在下一轮亮着卡，由模型同轮关卡。
func (s *ActivityService) closePendingQuestionByCoveringBody(ctx context.Context, taskID, body string) {
	body = strings.TrimSpace(body)
	if body == "" {
		return
	}
	open, err := s.activities.OpenRouterQuestionsByTask(ctx, taskID)
	if err != nil || len(open) == 0 {
		return
	}
	card := open[0]
	labels := pendingQuestionOptions(card.PayloadJSON)
	var matched string
	for _, label := range labels {
		if len([]rune(label)) >= 8 && strings.Contains(body, label) {
			matched = label
			break
		}
	}
	if matched == "" {
		return
	}
	if _, _, err := s.AnswerQuestionCardWithSource(ctx, taskID, card.ID,
		map[string]string{"q_0": matched}, QuestionAnswerSourceUser); err != nil {
		log.Printf("[kanban/ask] cover-close question %s failed: %v", card.ID, err)
	}
}

// dispatchUserActivity 把已落库的用户留言派发出去：route 模式交给 Router 决策；
// shadow 与旧路径（off）按 workflow_choice 起 Run 或直连回一轮，shadow 额外给
// Router 记一份观察样本。
func (s *ActivityService) dispatchUserActivity(
	ctx context.Context,
	task Task,
	userAct *TaskActivity,
	workflowVersionID *string,
) (*TaskActivity, *TaskActivity, error) {
	choice := userAct.WorkflowChoice

	// 服务端兜底关卡（#77）：普通 user_message 的正文若覆盖了任务里开着的
	// Router 提问卡某个选项的完整文本（主控/用户在对话里直接答复了提问、
	// 绕过 AnswerQuestionCard 入口的形态），在派发给 Router 之前先按
	// user 关卡并留痕，再由正常回合处理这条已经绑定的答复。判据是选项
	// 全文精确命中，不做任何猜测式启发；已绑定的答复留言（CreateUserReply
	// 来的）跳过，避免重复关卡。
	if s.activities != nil && strings.TrimSpace(userAct.ReplyToID) == "" {
		s.closePendingQuestionByCoveringBody(ctx, task.ID, userAct.Body)
	}

	// route / coordinate 接管「没指定 workflow」的留言。用户在界面上显式选了
	// 某个 workflow 或「纯对话」时，那是明确指令，不能再用 Router 猜一遍。
	if s.router != nil {
		mode := s.router.service.RouterConfig().ModeForRoot(task.RootID)
		if (mode == RouterModeRoute || mode == RouterModeCoordinate) && choice == CommentWorkflowChoiceEmpty {
			return s.dispatchRoutedUserActivity(ctx, task, userAct, mode)
		}
	}

	// shadow 的 Situation Brief 必须在旧路径分发之前取：旧路径一动手，active
	// execution / run 状态就变了，之后再取到的是「旧路径已经改变过的世界」。
	// 这里只做只读快照，任何失败都只丢观察样本，绝不影响用户留言的处理。
	var brief *SituationBrief
	router := s.router
	if router != nil {
		config := router.service.RouterConfig()
		if config.ModeForRoot(task.RootID) == RouterModeShadow {
			if snapshot, briefErr := buildSituationBrief(ctx, s.tasks, s.workflows, config, task, RouterTriggerUserMessage, userAct.ID); briefErr == nil {
				brief = snapshot
			}
		} else {
			router = nil
		}
	}

	agentAct, err := s.dispatchLegacyActivity(ctx, task, userAct, workflowVersionID, nil)
	var legacy *RouterLegacyAction
	if err == nil {
		legacy = legacyActionOf(task, userAct, agentAct)
	} else {
		legacy = &RouterLegacyAction{Kind: "failed", Error: strings.TrimSpace(err.Error())}
	}
	if router != nil && brief != nil {
		selection := activityTurnSelection(userAct)
		router.Enqueue(RouterTrigger{
			Kind:           RouterTriggerUserMessage,
			TaskID:         task.ID,
			RootID:         task.RootID,
			UserActivityID: userAct.ID,
			PlaceholderID:  activityIDOf(agentAct),
			TurnID:         "msg:" + userAct.ID,
			Mode:           RouterModeShadow,
			Agent:          selection.Agent,
			Model:          selection.Model,
			Effort:         selection.Effort,
			Brief:          brief,
			LegacyAction:   legacy,
		})
	}
	return userAct, agentAct, err
}

// dispatchRoutedUserActivity 同步留下可见占位，允许活动回合接收协调留言。
// mode 只用于回填触发（route / coordinate 共用同一条同步占位与动作应用路径）。
func (s *ActivityService) dispatchRoutedUserActivity(ctx context.Context, task Task, userAct *TaskActivity, mode RouterMode) (*TaskActivity, *TaskActivity, error) {
	placeholder := s.newAgentActivity(task, CommentWorkflowChoiceEmpty)
	if err := s.activities.Insert(ctx, placeholder); err != nil {
		return userAct, nil, err
	}
	s.broadcastCreated(placeholder)
	if err := s.prepareRouterTurn(ctx, task, placeholder); err != nil {
		return userAct, placeholder, nil
	}
	selection := activityTurnSelection(userAct)
	s.router.Enqueue(RouterTrigger{
		Kind:           RouterTriggerUserMessage,
		TaskID:         task.ID,
		RootID:         task.RootID,
		UserActivityID: userAct.ID,
		PlaceholderID:  placeholder.ID,
		TurnID:         "msg:" + userAct.ID,
		Mode:           mode,
		Agent:          selection.Agent,
		Model:          selection.Model,
		Effort:         selection.Effort,
	})
	return userAct, placeholder, nil
}

// dispatchLegacyActivity 是改造前的分发逻辑。placeholder 非空时复用它，
// 不再新插一条 agent 回复（Router 回落路径必须复用同步占位）。
func (s *ActivityService) dispatchLegacyActivity(
	ctx context.Context,
	task Task,
	userAct *TaskActivity,
	workflowVersionID *string,
	placeholder *TaskActivity,
) (*TaskActivity, error) {
	if userAct.WorkflowChoice == CommentWorkflowChoiceDisabled {
		// 「不用 workflow」不再是直连回合：从内置单节点 Workflow 开一个 Runflow。
		return s.beginBuiltInRun(ctx, task, userAct.Body, userAct.ID, placeholder, CommentWorkflowChoiceDisabled, activityTurnSelection(userAct))
	}
	return s.beginWorkflowRun(ctx, task, userAct.Body, userAct.WorkflowChoice, workflowVersionID, userAct.ID, placeholder, activityTurnSelection(userAct))
}

// activityTurnSelection 读取用户在一条留言上显式选择的执行档位。
// 存在 payload_json 里（随留言落库），Router 后台改道时仍能拿到同一个选择。
func activityTurnSelection(act *TaskActivity) TurnSelection {
	if act == nil || strings.TrimSpace(act.PayloadJSON) == "" {
		return TurnSelection{}
	}
	var payload struct {
		Agent       string `json:"agent"`
		Model       string `json:"model"`
		Effort      string `json:"effort"`
		FastService string `json:"fast_service"`
		Mode        string `json:"mode"`
	}
	if err := json.Unmarshal([]byte(act.PayloadJSON), &payload); err != nil {
		return TurnSelection{}
	}
	return TurnSelection{
		Agent:       payload.Agent,
		Model:       payload.Model,
		Effort:      payload.Effort,
		FastService: payload.FastService,
		Mode:        payload.Mode,
	}.normalized()
}

func activityTurnAgent(act *TaskActivity) string {
	return activityTurnSelection(act).Agent
}

func activityTurnModel(act *TaskActivity) string {
	return activityTurnSelection(act).Model
}

func legacyActionOf(task Task, userAct *TaskActivity, agentAct *TaskActivity) *RouterLegacyAction {
	if agentAct == nil {
		return &RouterLegacyAction{Kind: "failed"}
	}
	if agentAct.Status == ActivityStatusFailed {
		return &RouterLegacyAction{Kind: "failed", Error: strings.TrimSpace(agentAct.Summary)}
	}
	if userAct != nil && userAct.WorkflowChoice == CommentWorkflowChoiceDisabled {
		return &RouterLegacyAction{Kind: "direct"}
	}
	return &RouterLegacyAction{Kind: "workflow", RunID: agentAct.RunID}
}

// FallbackRoute 在 Router 失败或拒绝时把这一轮交回旧路径，并复用 Router 同步
// 落下的占位回复。已经应用的决策不会走这里（那会重复执行）。
func (s *ActivityService) FallbackRoute(ctx context.Context, taskID, userActivityID, placeholderID string) error {
	if s == nil || s.tasks == nil || s.activities == nil {
		return errors.New("activity service not configured")
	}
	task, err := s.tasks.GetTask(ctx, strings.TrimSpace(taskID))
	if err != nil {
		return err
	}
	userAct, err := s.activities.Get(ctx, strings.TrimSpace(userActivityID))
	if err != nil {
		return err
	}
	var placeholder *TaskActivity
	if id := strings.TrimSpace(placeholderID); id != "" {
		if act, loadErr := s.activities.Get(ctx, id); loadErr == nil {
			placeholder = act
		}
	}
	_, err = s.dispatchFallbackForPlaceholder(ctx, task, userAct, placeholder)
	return err
}

func (s *ActivityService) dispatchFallbackForPlaceholder(ctx context.Context, task Task, userAct *TaskActivity, placeholder *TaskActivity) (*TaskActivity, error) {
	agentAct, err := s.dispatchLegacyActivity(ctx, task, userAct, nil, placeholder)
	if err != nil {
		if agentAct != nil {
			s.failActivity(ctx, agentAct, err)
		}
		return agentAct, err
	}
	return agentAct, nil
}

func activityIDOf(activity *TaskActivity) string {
	if activity == nil {
		return ""
	}
	return activity.ID
}
