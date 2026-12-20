package kanban

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// resolveDeliveryTargets 在事务内的活动节点快照上解析投递目标。广播要求每个活动
// 节点都已有会话：部分可达的广播等于静默丢消息。
func resolveDeliveryTargets(active []RunflowNode, nodeIDs []string, broadcast bool) ([]RunflowNode, error) {
	requireSession := func(n RunflowNode) error {
		if strings.TrimSpace(n.SessionKey) == "" {
			return fmt.Errorf("%w: node %q has no session yet", ErrCommentTargetNotActive, n.NodeID)
		}
		return nil
	}
	if broadcast {
		if len(active) == 0 {
			return nil, ErrCommentTargetNotActive
		}
		for _, n := range active {
			if err := requireSession(n); err != nil {
				return nil, err
			}
		}
		return active, nil
	}
	if len(nodeIDs) > 0 {
		seen := make(map[string]struct{}, len(nodeIDs))
		out := make([]RunflowNode, 0, len(nodeIDs))
		for _, id := range nodeIDs {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			found := false
			for _, n := range active {
				if n.NodeID != id {
					continue
				}
				if err := requireSession(n); err != nil {
					return nil, err
				}
				seen[id] = struct{}{}
				out = append(out, n)
				found = true
				break
			}
			if !found {
				return nil, fmt.Errorf("%w: node %q", ErrCommentTargetNotActive, id)
			}
		}
		if len(out) == 0 {
			return nil, ErrCommentTargetNotActive
		}
		return out, nil
	}
	if len(active) != 1 {
		return nil, fmt.Errorf("%w: %d active agent nodes, deliver needs node_id or broadcast", ErrCommentTargetNotActive, len(active))
	}
	if err := requireSession(active[0]); err != nil {
		return nil, err
	}
	return active[:1], nil
}

func continueRequestFromBinding(taskID, commentID string, b workflowCommentBinding, now time.Time) ContinueRequest {
	return ContinueRequest{
		RequestID: commentID, TaskID: taskID, CommentID: commentID,
		Status: b.Status, RunflowNodeID: b.RunflowNodeID, SessionKey: b.SessionKey,
		CreatedAt: now, UpdatedAt: now,
	}
}

func fanoutRequestsTx(ctx context.Context, tx *sql.Tx, taskID, activityID string) ([]ContinueRequest, error) {
	prefix := activityID + "@fanout@"
	rows, err := tx.QueryContext(ctx,
		`SELECT request_id, task_id, comment_id, status, node_run_id, session_key, created_at, updated_at
		 FROM continue_requests WHERE task_id=? AND substr(comment_id, 1, ?)=? ORDER BY rowid`,
		taskID, len(prefix), prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ContinueRequest
	for rows.Next() {
		var req ContinueRequest
		var created, updated string
		if err := rows.Scan(&req.RequestID, &req.TaskID, &req.CommentID, &req.Status, &req.RunflowNodeID, &req.SessionKey, &created, &updated); err != nil {
			return nil, err
		}
		req.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		req.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
		out = append(out, req)
	}
	return out, rows.Err()
}
