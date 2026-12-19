package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// withdrawCommentTool 撤回一条还没投递的排队留言。目标必须列在
// brief.execution.pending_comments 里；apply 阶段不再自己猜是哪条。
func (e *routerToolEnv) withdrawCommentTool() RouterToolSpec {
	return RouterToolSpec{
		Name:        "router_withdraw_comment",
		Description: withdrawCommentDescription,
		Object:      RouterToolTask,
		Action:      "withdraw_comment",
		Class:       RouterToolWrite,
		InputSchema: withdrawCommentSchema(),
		Handler:     e.withdrawCommentHandler(),
	}
}

const withdrawCommentDescription = "撤回一条排队中的用户留言：" +
	"它还没被任何节点消费时才撤得掉。只能撤 router_inspect_runflow 返回的 execution.pending_comments 里列出的那些；" +
	"已经投出去或被标 needs_user 的留言撤不回。撤回不改执行、不动节点，" +
	"只把这条正文从投递队列里摘掉，并留一条可见记录。"

func withdrawCommentSchema() map[string]any {
	return objectSchema(map[string]any{
		"comment_id": map[string]any{"type": "string"},
		"reason":     map[string]any{"type": "string", "minLength": 1},
	}, []string{"comment_id", "reason"})
}

func (e *routerToolEnv) withdrawCommentHandler() func(context.Context, json.RawMessage) (string, error) {
	return func(ctx context.Context, raw json.RawMessage) (string, error) {
		var args struct {
			CommentID string `json:"comment_id"`
			Reason    string `json:"reason"`
		}
		if err := json.Unmarshal(raw, &args); err != nil {
			return "", err
		}
		commentID := strings.TrimSpace(args.CommentID)
		reason := strings.TrimSpace(args.Reason)
		if commentID == "" {
			return "", fmt.Errorf("comment_id required; pending comments: %s", e.pendingCommentList())
		}
		if reason == "" {
			return "", fmt.Errorf("reason required: 撤回要留下为什么撤")
		}
		if e.brief == nil {
			return "", fmt.Errorf("no situation brief this turn")
		}
		if !e.pendingCommentKnown(commentID) {
			return "", fmt.Errorf("comment %q is not queued; withdrawable: %s", commentID, e.pendingCommentList())
		}
		e.record(RouterAction{
			Kind:      RouterActionWithdrawComment,
			CommentID: commentID,
			Purpose:   "progress",
			Body:      truncateRouterText(reason, supervisionSummaryLimit),
		})
		return fmt.Sprintf("已登记撤回 %s：%s", commentID, reason), nil
	}
}

func (e *routerToolEnv) pendingComments() []QueuedComment {
	if e == nil || e.brief == nil || e.brief.Execution == nil {
		return nil
	}
	return e.brief.Execution.PendingComments
}

func (e *routerToolEnv) pendingCommentKnown(commentID string) bool {
	for _, c := range e.pendingComments() {
		if c.CommentID == commentID {
			return true
		}
	}
	return false
}

func (e *routerToolEnv) pendingCommentList() string {
	queued := e.pendingComments()
	if len(queued) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(queued))
	for _, c := range queued {
		parts = append(parts, c.CommentID+"("+c.Status+")")
	}
	return strings.Join(parts, ", ")
}

// validateWithdrawCommentAction 要求目标列在本轮 brief 的排队里，且带着理由。
// 这一层挡的是「撤回一条已经投出去的留言」：那已经不是撤回，是伪造。
func validateWithdrawCommentAction(brief *SituationBrief, action RouterAction) error {
	if strings.TrimSpace(action.Body) == "" {
		return errors.New("withdraw_comment reason required")
	}
	commentID := strings.TrimSpace(action.CommentID)
	if commentID == "" {
		return errors.New("withdraw_comment comment_id required")
	}
	if brief == nil {
		return errors.New("withdraw_comment requires a situation brief")
	}
	for _, queued := range brief.Execution.PendingComments {
		if queued.CommentID == commentID {
			return nil
		}
	}
	return fmt.Errorf("comment %q is not queued; withdrawable: %s", commentID, pendingCommentNames(brief))
}

func pendingCommentNames(brief *SituationBrief) string {
	if brief == nil || brief.Execution == nil {
		return "none"
	}
	queued := brief.Execution.PendingComments
	if len(queued) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(queued))
	for _, c := range queued {
		parts = append(parts, c.CommentID+"("+c.Status+")")
	}
	return strings.Join(parts, ", ")
}
