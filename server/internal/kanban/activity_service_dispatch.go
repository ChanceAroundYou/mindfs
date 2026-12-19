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

// 用户的执行偏好保存在留言上，不是绕过 Router 的派发许可。
func (s *ActivityService) dispatchUserActivity(ctx context.Context, task Task, userAct *TaskActivity) (*TaskActivity, *TaskActivity, error) {
	placeholder, err := s.scheduleInstructions(ctx, task, userAct.ID)
	return userAct, placeholder, err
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
