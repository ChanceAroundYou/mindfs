package kanban

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

// ActivityCommentAdmin 是留言队列的撤回端口。nil 时 withdraw_comment 明确失败。
type ActivityCommentAdmin interface {
	WithdrawQueuedCommentForRouter(ctx context.Context, rootID, taskID, commentID, reason string) (CommentWithdraw, error)
}

// SetCommentAdmin 装配留言撤回端口。装配期调用一次。
func (s *ActivityService) SetCommentAdmin(a ActivityCommentAdmin) {
	s.commentAdmin = a
}

func (s *ActivityService) applyRouteWithdrawComment(ctx context.Context, decision *RouterDecision, task Task, action RouterAction) error {
	if s.commentAdmin == nil {
		return errors.New("withdraw_comment is not available: comment admin not configured")
	}
	commentID := strings.TrimSpace(action.CommentID)
	if commentID == "" {
		return errors.New("withdraw_comment: comment_id required")
	}
	result, err := s.commentAdmin.WithdrawQueuedCommentForRouter(ctx, task.RootID, decision.TaskID, commentID, strings.TrimSpace(action.Body))
	if err != nil {
		return err
	}
	body := "已撤回排队留言 " + result.CommentID + "：" + truncateRouterText(result.Body, routerBriefNodeExcerpt)
	if reason := strings.TrimSpace(result.Reason); reason != "" {
		body += "（" + reason + "）"
	}
	body += " 它不再投递，正文留在时间线里。执行未被改动。"
	return s.recordNodeAdminNote(ctx, decision, task,
		"route-withdraw:"+decision.ID+":"+strconv.Itoa(action.Seq), body)
}
