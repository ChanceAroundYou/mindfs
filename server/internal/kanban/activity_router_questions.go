package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Router 提问的统一作答入口。
//
// 提问真值是 pending_asks（source=router）。作答把答案落成下一条用户留言，
// Router 才能拿到一个 user_message 回合；普通文本提到某个选项不等于提交回答。
// 迁移前的提问活动卡已退役，按旧卡 ID 作答会得到 ErrLegacyQuestionRetired。

// routerQuestionSource 标记迁移前旧提问活动卡是 Router 发起的，仅用于识别
// 旧卡并返回明确的退役错误。
const routerQuestionSource = "router"

// 提问作答的审计来源：任何明确回答都必须走 AnswerQuestionCard 并记录
// answered_by；普通聊天文本不能绕过入口假关闭。
const (
	QuestionAnswerSourceUser       = "user"
	QuestionAnswerSourceController = "controller"
	QuestionAnswerSourceRouter     = "router"
)

// ErrQuestionAnswerSourceUnknown 是非法 answered_by 的哨兵错误（HTTP 映射 400）。
var ErrQuestionAnswerSourceUnknown = errors.New("unknown question answer source")

func validQuestionAnswerSource(source string) bool {
	switch source {
	case QuestionAnswerSourceUser, QuestionAnswerSourceController, QuestionAnswerSourceRouter:
		return true
	}
	return false
}

var (
	// ErrQuestionSessionBound 表示这张提问卡属于某个会话里的 tool call：答案
	// 必须回到那个会话（tool_result），当成任务留言派发会让 Agent 收不到。
	ErrQuestionSessionBound = errors.New("question is bound to a session")
	// ErrLegacyQuestionRetired 表示提交的是迁移前的提问活动卡 ID；统一入口只认
	// pending_asks 主键，旧卡不再作答。
	ErrLegacyQuestionRetired = errors.New("legacy router question card retired; answer by pending ask id")
	// ErrQuestionAnswerRequired 表示提交里没有任何答案。
	ErrQuestionAnswerRequired = errors.New("question answer required")
)

// legacyRouterQuestionPayload 只解析旧提问卡载荷里的 source 字段，用来区分
// 「会话里的卡」与「已退役的 Router 旧卡」。
type legacyRouterQuestionPayload struct {
	Source string `json:"source"`
}

// AnswerQuestionCard 回答一条 Router 提问待办（网页点击）。
//
// 答案落成下一条用户留言并把待办收口为 delivered；多题时把「问题 → 答案」
// 逐条写进留言正文，Router 读到的是一条说得清的普通留言。
func (s *ActivityService) AnswerQuestionCard(
	ctx context.Context,
	taskID, questionID string,
	answers map[string]string,
) (*TaskActivity, *TaskActivity, error) {
	return s.AnswerQuestionCardWithSource(ctx, taskID, questionID, answers, QuestionAnswerSourceUser)
}

// AnswerQuestionCardWithSource 与 AnswerQuestionCard 相同，但显式记录
// answered_by（user/controller）；Router 不能回答自己的提问。
func (s *ActivityService) AnswerQuestionCardWithSource(
	ctx context.Context,
	taskID, questionID string,
	answers map[string]string,
	answeredBy string,
) (*TaskActivity, *TaskActivity, error) {
	if s == nil || s.activities == nil {
		return nil, nil, errors.New("activity service not configured")
	}
	taskID = strings.TrimSpace(taskID)
	questionID = strings.TrimSpace(questionID)
	answeredBy = strings.TrimSpace(answeredBy)
	if answeredBy == "" {
		answeredBy = QuestionAnswerSourceUser
	}
	if !validQuestionAnswerSource(answeredBy) {
		return nil, nil, fmt.Errorf("%w %q", ErrQuestionAnswerSourceUnknown, answeredBy)
	}
	if taskID == "" || questionID == "" {
		return nil, nil, ErrActivityNotFound
	}
	// 新运行时的提问卡真值是 PendingAsk（ID 为待办主键）：回答落成下一条
	// 用户留言并收口待办，不写任何活动行。
	if ask, askErr := s.routerQuestionAskByID(ctx, taskID, questionID); askErr == nil {
		task, taskErr := s.tasks.GetTask(ctx, taskID)
		if taskErr != nil {
			return nil, nil, taskErr
		}
		if _, err := s.AnswerRouterQuestionAsk(ctx, task, ask, answers, answeredBy); err != nil {
			return nil, nil, err
		}
		return nil, nil, nil
	} else if legacyErr := s.legacyQuestionCardError(ctx, taskID, questionID); legacyErr != nil {
		return nil, nil, legacyErr
	} else {
		return nil, nil, askErr
	}
}

// legacyQuestionCardError 只用于把迁移前旧提问活动卡的 ID 识别成明确错误：
// 旧卡不再执行任何作答兼容路径（作答真值只有 pending_asks）。
func (s *ActivityService) legacyQuestionCardError(ctx context.Context, taskID, questionID string) error {
	if s == nil || s.activities == nil {
		return nil
	}
	question, err := s.activities.Get(ctx, strings.TrimSpace(questionID))
	if err != nil {
		if errors.Is(err, ErrActivityNotFound) {
			return nil
		}
		return err
	}
	if question.TaskID != strings.TrimSpace(taskID) || question.Type != ActivityTypeQuestion {
		return ErrActivityNotFound
	}
	var payload legacyRouterQuestionPayload
	if raw := strings.TrimSpace(question.PayloadJSON); raw != "" {
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return fmt.Errorf("question payload: %w", err)
		}
	}
	if payload.Source != routerQuestionSource {
		return ErrQuestionSessionBound
	}
	return ErrLegacyQuestionRetired
}
