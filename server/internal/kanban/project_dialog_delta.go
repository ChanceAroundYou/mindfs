package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Project Router P2 项目主对话增量背景（G-WTQ）。
//
// 第二个回合起只带游标之后的增量和仍待答的跨时间线用户原文，不重复已经进入过成功
// 回合的历史。游标取自同项目、同上下文、活动且提示版本匹配的上一次成功回合；
// 首轮、失败、重开、提示版本不匹配或找不到可信游标时保守回落完整背景。
// 正常增量路径在 SQL 里按 seq 过滤历史，不先把全部历史读入再筛。

const projectDialogTurnIDPrefix = "dialog:"

// projectDialogPendingCrossTimelineSelect 取仍待答的跨时间线用户原文。
// 待答状态只认 router_pending_user_inputs，时间线过滤与封套的背景规则一致。
const projectDialogPendingCrossTimelineSelect = `
SELECT p.id, p.root_id, p.project_id, p.context_key, p.owner_id, p.seq,
  p.reply_id, p.reply_to_id, p.client_message_id, p.body, p.origin, p.source,
  p.timeline, p.attachments_json, p.state, p.created_at
FROM project_dialog_messages p
JOIN router_pending_user_inputs q
  ON q.root_id = p.root_id AND q.message_id = p.id AND q.scope_key = ?
WHERE p.root_id = ? AND p.project_id = ? AND p.context_key = ?
  AND q.state = 'pending' AND p.origin = ? AND p.timeline <> ? AND p.seq <> ?
ORDER BY p.seq ASC`

// projectDialogPrior 是一次背景来源读取的结果。
type projectDialogPrior struct {
	Messages  []ProjectDialogMessage
	Delta     bool
	CursorSeq int64
}

// projectDialogTurnMessageID 只有活动且提示版本匹配的项目上下文会话才算可信游标。
// 回合标识必须是 dialog:<message id>，其他来源（手动编排、任务范围）不参与。
func projectDialogTurnMessageID(rec *RouterSessionRecord) (string, bool) {
	if rec == nil || rec.Status != RouterSessionActive {
		return "", false
	}
	if strings.TrimSpace(rec.PromptHash) != projectRouterPromptHash() {
		return "", false
	}
	turnID := strings.TrimSpace(rec.TurnID)
	if !strings.HasPrefix(turnID, projectDialogTurnIDPrefix) {
		return "", false
	}
	messageID := strings.TrimSpace(strings.TrimPrefix(turnID, projectDialogTurnIDPrefix))
	if messageID == "" {
		return "", false
	}
	return messageID, true
}

func projectDialogMessageSeq(ctx context.Context, db *sql.DB, rootID, projectID, contextKey, messageID string) (int64, error) {
	var seq int64
	err := db.QueryRowContext(ctx, `
SELECT seq FROM project_dialog_messages
WHERE root_id = ? AND project_id = ? AND context_key = ? AND id = ?`,
		rootID, projectID, contextKey, messageID).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("project dialog: cursor lookup: %w", err)
	}
	return seq, nil
}

// projectDialogDeltaMessages 只读游标之后、当前消息之前的原文。
func projectDialogDeltaMessages(ctx context.Context, db *sql.DB, rootID, projectID, contextKey string, afterSeq, beforeSeq int64) ([]ProjectDialogMessage, error) {
	if beforeSeq <= afterSeq {
		return nil, nil
	}
	return queryProjectDialogMessages(ctx, db, projectDialogSelect+`
 WHERE root_id = ? AND project_id = ? AND context_key = ? AND seq > ? AND seq < ?
 ORDER BY seq ASC`, rootID, projectID, contextKey, afterSeq, beforeSeq)
}

// projectDialogPendingCrossTimelineMessages 取仍未答复的跨时间线用户原文。
func projectDialogPendingCrossTimelineMessages(ctx context.Context, db *sql.DB, rootID, projectID, contextKey, timeline string, currentSeq int64) ([]ProjectDialogMessage, error) {
	if err := routerReplyLedgerForDB(db).ensureSchema(ctx); err != nil {
		return nil, err
	}
	return queryProjectDialogMessages(ctx, db, projectDialogPendingCrossTimelineSelect,
		projectDialogScopeKey(projectID, contextKey), rootID, projectID, contextKey,
		ProjectDialogOriginUser, timeline, currentSeq)
}

func queryProjectDialogMessages(ctx context.Context, db *sql.DB, query string, args ...any) ([]ProjectDialogMessage, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ProjectDialogMessage, 0)
	for rows.Next() {
		msg, err := scanProjectDialogMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, rows.Err()
}

// projectDialogPriorMessages 返回当前回合要带的背景来源。可信游标存在时只取增量；
// 否则保留完整背景。两种结果都按 seq 升序，来源顺序不变。
func (s *Service) projectDialogPriorMessages(ctx context.Context, store *TaskStore, msg ProjectDialogMessage, contextKey string) (projectDialogPrior, error) {
	if err := ensureProjectDialogSchema(ctx, store.db); err != nil {
		return projectDialogPrior{}, err
	}
	if msg.Sequence > 0 {
		rec, err := s.RouterSessionForProjectContext(ctx, msg.RootID, msg.ProjectID, contextKey)
		if err != nil {
			return projectDialogPrior{}, err
		}
		if messageID, ok := projectDialogTurnMessageID(rec); ok {
			cursorSeq, err := projectDialogMessageSeq(ctx, store.db, msg.RootID, msg.ProjectID, contextKey, messageID)
			if err != nil {
				return projectDialogPrior{}, err
			}
			if cursorSeq > 0 {
				delta, err := projectDialogDeltaMessages(ctx, store.db, msg.RootID, msg.ProjectID, contextKey,
					cursorSeq, msg.Sequence)
				if err != nil {
					return projectDialogPrior{}, err
				}
				pending, err := projectDialogPendingCrossTimelineMessages(ctx, store.db,
					msg.RootID, msg.ProjectID, contextKey, msg.Timeline, msg.Sequence)
				if err != nil {
					return projectDialogPrior{}, err
				}
				return projectDialogPrior{
					Messages:  mergeProjectDialogMessages(delta, pending),
					Delta:     true,
					CursorSeq: cursorSeq,
				}, nil
			}
		}
	}
	// 首轮、失败、重开、提示版本不匹配或找不到游标消息：保守保留完整背景。
	messages, err := s.ProjectDialogMessages(ctx, msg.RootID, msg.ProjectID, contextKey)
	if err != nil {
		return projectDialogPrior{}, err
	}
	return projectDialogPrior{Messages: messages}, nil
}

// mergeProjectDialogMessages 合并增量与未答原文，按消息身份去重并保持 seq 顺序。
func mergeProjectDialogMessages(delta, pending []ProjectDialogMessage) []ProjectDialogMessage {
	out := make([]ProjectDialogMessage, 0, len(delta)+len(pending))
	out = append(out, delta...)
	for _, msg := range pending {
		if slices.ContainsFunc(out, func(existing ProjectDialogMessage) bool { return existing.ID == msg.ID }) {
			continue
		}
		out = append(out, msg)
	}
	slices.SortStableFunc(out, func(a, b ProjectDialogMessage) int {
		return cmpProjectDialogSeq(a.Sequence, b.Sequence)
	})
	return out
}

func cmpProjectDialogSeq(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}
