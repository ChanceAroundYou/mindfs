package mindfs

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// TaskConversationTurn 只包含面向用户的正文，不暴露会话、简报或工具参数。
type TaskConversationTurn struct {
	Seq       int       `json:"seq"`
	Role      string    `json:"role"`
	Text      string    `json:"text"`
	Timestamp time.Time `json:"timestamp"`
}

func (s *Service) TaskConversation(ctx context.Context, rootID, taskID string, before, limit int) ([]TaskConversationTurn, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return nil, err
	}
	if _, err = store.GetTask(ctx, taskID); err != nil {
		return nil, err
	}
	return store.taskConversation(ctx, taskID, before, limit)
}

func (s *TaskStore) taskConversation(ctx context.Context, taskID string, before, limit int) ([]TaskConversationTurn, error) {
	completion, _, err := s.GetTaskCompletion(ctx, taskID)
	if err != nil {
		return nil, err
	}
	first, found, err := ordinaryUserMessage(ctx, s.db, taskID)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,trigger_kind,status,created_at,
 CASE WHEN trigger_kind=? THEN brief_json ELSE '' END,actions_json FROM router_decisions
 WHERE task_id=? AND (trigger_kind=? OR status=?) ORDER BY created_at,id`, RouterTriggerUserMessage, taskID, RouterTriggerUserMessage, RouterDecisionApplied)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	turns := make([]TaskConversationTurn, 0)
	seen := map[string]bool{}
	if found && (before <= 0 || before > 1) {
		seen[first.ID] = true
		turns = append(turns, TaskConversationTurn{1, "user", first.Body, first.At})
	}
	for rows.Next() {
		var d RouterDecision
		var at, raw string
		if err := rows.Scan(&d.ID, &d.TriggerKind, &d.Status, &at, &d.BriefJSON, &raw); err != nil {
			return nil, err
		}
		d.CreatedAt = parseRouterTime(at)
		if d.TriggerKind == RouterTriggerUserMessage {
			var brief routerBriefWithTrigger
			if json.Unmarshal([]byte(d.BriefJSON), &brief) == nil {
				if m := brief.Trigger.UserMessage; m != nil && m.ID != "" && !seen[m.ID] && strings.TrimSpace(m.Body) != "" {
					seen[m.ID] = true
					stamp := parseRouterTime(m.At)
					if stamp.IsZero() {
						stamp = d.CreatedAt
					}
					turns = append(turns, TaskConversationTurn{len(turns) + 1, "user", m.Body, stamp})
				}
			}
		}
		if d.Status == RouterDecisionApplied && raw != "" {
			if err := json.Unmarshal([]byte(raw), &d.Actions); err != nil {
				return nil, err
			}
			turns = appendPublicReplies(turns, &d, completion)
		}
		if before > 0 && len(turns) >= before-1 {
			turns = turns[:before-1]
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if limit > 0 && len(turns) > limit {
		turns = turns[len(turns)-limit:]
	}
	return turns, nil
}

func appendPublicReplies(turns []TaskConversationTurn, d *RouterDecision, c TaskCompletion) []TaskConversationTurn {
	seen := map[string]bool{}
	for _, a := range d.Actions {
		var text string
		switch {
		case (a.Kind == RouterActionSay || a.Kind == RouterActionNotifyUser) && a.MessageUser:
			if routeSaySuppressedByHandoff(d, a) && !isOpeningSay(d, a) {
				continue
			}
			text = strings.TrimSpace(a.Body)
		case a.Kind == RouterActionComplete && c.DecisionID == d.ID && c.Status == CompletionStatusCompleted:
			text = strings.TrimSpace(a.Summary)
		}
		if text != "" && !seen[text] {
			seen[text] = true
			turns = append(turns, TaskConversationTurn{len(turns) + 1, "assistant", text, d.CreatedAt})
		}
	}
	return turns
}
