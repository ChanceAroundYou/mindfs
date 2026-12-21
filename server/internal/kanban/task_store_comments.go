package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// ErrCommentConflict 表示同一 (task_id, comment_id) 携带不同 author/body。
var ErrCommentConflict = errors.New("comment id conflict: different author or body")

func (s *TaskStore) migrateComments() error {
	// 建表语句集中在 schema.go：这里用最宽的 canonical 版本（task_activities 含
	// root_id/status/...）。留言投递旧表（continue_requests / outbox_items）已随
	// G-WTQ 退役，本步骤不再建它们；存量库的排空与 DROP 在 012-retire-outbox。
	if _, err := s.db.Exec(schemaTaskActivitiesDDL); err != nil {
		return err
	}
	if _, err := s.db.Exec(schemaNodeRunsDDL); err != nil {
		return err
	}
	// D13/Task 3 Activity 关联：agent_reply/attention 要能指回产生它的 Run/RunflowNode。
	// 旧行与 legacy 留言留空串，读取端保持兼容。
	alters := []string{
		`ALTER TABLE task_activities ADD COLUMN run_id TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE task_activities ADD COLUMN node_run_id TEXT NOT NULL DEFAULT ''`,
	}
	for _, stmt := range alters {
		if _, err := s.db.Exec(stmt); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
			return err
		}
	}
	return nil
}

func normalizePostCommentInput(in PostCommentInput) (PostCommentInput, error) {
	in.TaskID = strings.TrimSpace(in.TaskID)
	in.CommentID = strings.TrimSpace(in.CommentID)
	in.Author = strings.TrimSpace(in.Author)
	in.Role = strings.TrimSpace(in.Role)
	in.Body = strings.TrimSpace(in.Body)
	in.Type = strings.TrimSpace(in.Type)
	in.WorkflowChoice = strings.TrimSpace(in.WorkflowChoice)
	in.WorkflowVersionID = strings.TrimSpace(in.WorkflowVersionID)
	in.ExpectedRunflowNodeID = strings.TrimSpace(in.ExpectedRunflowNodeID)
	if in.TaskID == "" {
		return in, errors.New("task id required")
	}
	if in.CommentID == "" {
		return in, errors.New("comment id required")
	}
	if in.Body == "" {
		return in, errors.New("body required")
	}
	if in.Type == "" {
		in.Type = ActivityTypeUserComment
	}
	if in.WorkflowChoice == "" {
		in.WorkflowChoice = CommentWorkflowChoiceEmpty
	}
	switch in.WorkflowChoice {
	case CommentWorkflowChoiceSpecified:
		if in.WorkflowVersionID == "" {
			return in, errors.New("workflow version id required for specified choice")
		}
	case CommentWorkflowChoiceDisabled, CommentWorkflowChoiceEmpty:
	default:
		return in, errors.New("invalid workflow choice")
	}
	return in, nil
}

func (s *TaskStore) PostComment(ctx context.Context, in PostCommentInput) (TaskActivity, ContinueRequest, error) {
	in, err := normalizePostCommentInput(in)
	if err != nil {
		return TaskActivity{}, ContinueRequest{}, err
	}
	// 任务必须存在（沿用 GetTask 的 sql.ErrNoRows 语义）
	if _, err := s.GetTask(ctx, in.TaskID); err != nil {
		return TaskActivity{}, ContinueRequest{}, err
	}
	now := s.now().UTC()
	status := ContinueRequestQueued
	isTerminal := func(st string) bool { return st == StatusSuccess || st == StatusFail || st == StatusCancelled }
	task, _ := s.GetTask(ctx, in.TaskID)
	if isTerminal(task.Status) {
		status = ContinueRequestBlocked
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return TaskActivity{}, ContinueRequest{}, err
	}
	defer tx.Rollback()
	// 幂等：已有则比对 author/body
	var exAuthor, exBody string
	err = tx.QueryRowContext(ctx, `SELECT author, body FROM task_activities WHERE task_id = ? AND id = ?`, in.TaskID, in.CommentID).Scan(&exAuthor, &exBody)
	if err == nil {
		if exAuthor != in.Author || exBody != in.Body {
			return TaskActivity{}, ContinueRequest{}, ErrCommentConflict
		}
		act, err := scanActivity(tx, in.TaskID, in.CommentID)
		if err != nil {
			return TaskActivity{}, ContinueRequest{}, err
		}
		msg, scanErr := s.getCommentMessageTx(ctx, tx, in.TaskID, in.CommentID)
		if scanErr != nil {
			// 旧行补写队列副本。历史留言不重新判定绑定：绑定必须停在首次
			// 提交那一刻，重试不得把它改投到后来启动的节点。
			if _, cerr := s.ensureCommentQueueRow(ctx, tx, in.TaskID, in.CommentID, in.Body); cerr != nil {
				return TaskActivity{}, ContinueRequest{}, cerr
			}
			if status == ContinueRequestBlocked {
				if derr := blockCommentMessageTx(ctx, s, tx, in.TaskID, in.CommentID); derr != nil {
					return TaskActivity{}, ContinueRequest{}, derr
				}
			}
			req := ContinueRequest{RequestID: in.CommentID, TaskID: in.TaskID, CommentID: in.CommentID, Status: status, CreatedAt: now, UpdatedAt: now}
			if err := tx.Commit(); err != nil {
				return TaskActivity{}, ContinueRequest{}, err
			}
			return act, req, nil
		}
		bound := commentQueueRunflowNodeIDTx(ctx, tx, msg)
		if e := strings.TrimSpace(in.ExpectedRunflowNodeID); e != "" && msg.NodeID != "" && e != bound {
			return TaskActivity{}, ContinueRequest{}, ErrCommentBindingConflict
		}
		req := ContinueRequest{
			RequestID: in.CommentID, TaskID: in.TaskID, CommentID: in.CommentID,
			Status: commentStatusFromState(msg.State), RunflowNodeID: bound, SessionKey: msg.TargetSessionKey,
			CreatedAt: msg.CreatedAt, UpdatedAt: msg.CreatedAt,
		}
		if err := tx.Commit(); err != nil {
			return TaskActivity{}, ContinueRequest{}, err
		}
		return act, req, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return TaskActivity{}, ContinueRequest{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO task_activities (id, task_id, type, author, role, body, workflow_choice, workflow_version_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.CommentID, in.TaskID, in.Type, in.Author, in.Role, in.Body, in.WorkflowChoice, in.WorkflowVersionID, now.Format(time.RFC3339Nano)); err != nil {
		return TaskActivity{}, ContinueRequest{}, err
	}
	if _, err := s.ensureCommentQueueRow(ctx, tx, in.TaskID, in.CommentID, in.Body); err != nil {
		return TaskActivity{}, ContinueRequest{}, err
	}
	req := ContinueRequest{RequestID: in.CommentID, TaskID: in.TaskID, CommentID: in.CommentID, Status: status, CreatedAt: now, UpdatedAt: now}
	if !isTerminal(task.Status) {
		b, err := s.bindCommentInTx(ctx, tx, in.TaskID, in.CommentID, in.ExpectedRunflowNodeID)
		if err != nil {
			return TaskActivity{}, ContinueRequest{}, err
		}
		req = ContinueRequest{RequestID: in.CommentID, TaskID: in.TaskID, CommentID: in.CommentID,
			Status: b.Status, RunflowNodeID: b.RunflowNodeID, SessionKey: b.SessionKey, CreatedAt: now, UpdatedAt: now}
	} else {
		// 终态任务上的留言标 blocked 留在队列里，不删行。
		if err := blockCommentMessageTx(ctx, s, tx, in.TaskID, in.CommentID); err != nil {
			return TaskActivity{}, ContinueRequest{}, err
		}
	}
	act, err := scanActivity(tx, in.TaskID, in.CommentID)
	if err != nil {
		return TaskActivity{}, ContinueRequest{}, err
	}
	if err := tx.Commit(); err != nil {
		return TaskActivity{}, ContinueRequest{}, err
	}
	return act, req, nil
}

func parseTime(t time.Time) time.Time { return t }

func scanActivity(q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, taskID, id string) (TaskActivity, error) {
	var a TaskActivity
	var created string
	err := q.QueryRowContext(context.Background(), `SELECT id, task_id, type, author, role, body, workflow_choice, workflow_version_id, severity, class, run_id, node_run_id, created_at FROM task_activities WHERE task_id = ? AND id = ?`, taskID, id).Scan(&a.ID, &a.TaskID, &a.Type, &a.Author, &a.Role, &a.Body, &a.WorkflowChoice, &a.WorkflowVersionID, &a.Severity, &a.Class, &a.RunID, &a.RunflowNodeID, &created)
	if err != nil {
		return TaskActivity{}, err
	}
	a.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	return a, nil
}

// AppendTaskActivity writes one system/agent activity correlated to a workflow
// run/node. It is idempotent on (task_id,id): the first row wins, so a retried
// callback cannot duplicate the reply.
func (s *TaskStore) AppendTaskActivity(ctx context.Context, a TaskActivity) (TaskActivity, error) {
	a.TaskID = strings.TrimSpace(a.TaskID)
	a.ID = strings.TrimSpace(a.ID)
	a.Type = strings.TrimSpace(a.Type)
	if a.TaskID == "" || a.ID == "" || a.Type == "" {
		return TaskActivity{}, errors.New("activity task id, id and type required")
	}
	now := s.now().UTC()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = now
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO task_activities (id, task_id, type, author, role, body, workflow_choice, workflow_version_id, severity, class, run_id, node_run_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(task_id,id) DO NOTHING`,
		a.ID, a.TaskID, a.Type, a.Author, a.Role, a.Body, a.WorkflowChoice, a.WorkflowVersionID, a.Severity, a.Class, a.RunID, a.RunflowNodeID, a.CreatedAt.Format(time.RFC3339Nano)); err != nil {
		return TaskActivity{}, err
	}
	return scanActivity(s.db, a.TaskID, a.ID)
}

func (s *TaskStore) ListActivities(ctx context.Context, taskID string) ([]TaskActivity, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, task_id, type, author, role, body, workflow_choice, workflow_version_id, severity, class, run_id, node_run_id, created_at FROM task_activities WHERE task_id = ? ORDER BY created_at ASC`, strings.TrimSpace(taskID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []TaskActivity{}
	for rows.Next() {
		var a TaskActivity
		var created string
		if err := rows.Scan(&a.ID, &a.TaskID, &a.Type, &a.Author, &a.Role, &a.Body, &a.WorkflowChoice, &a.WorkflowVersionID, &a.Severity, &a.Class, &a.RunID, &a.RunflowNodeID, &created); err != nil {
			return nil, err
		}
		a.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		items = append(items, a)
	}
	return items, rows.Err()
}

// ListContinueRequests 按入队顺序列出某任务尚未消费的留言。它保留了旧名字与
// ContinueRequest 形态，但数据来自 message_queue —— 旧投影表已退役。
func (s *TaskStore) ListContinueRequests(ctx context.Context, taskID string) ([]ContinueRequest, error) {
	taskID = strings.TrimSpace(taskID)
	type row struct {
		msgID, rowTaskID, key, state string
		runID, nodeID, nodeRunID     string
		version                      int64
		sessionKey, created          string
	}
	var rows []row
	// 先读完再解 attempt：游标没关就在同一个库上再查会把自己饿死。
	qrows, err := s.db.QueryContext(ctx,
		// 只列 node 通道：那是「投给某个节点」的留言。router 通道是 Router 自己的
		// 收件箱，不是用户的留言历史。
		`SELECT q.id, q.task_id, q.idempotency_key, q.state, q.runflow_id, q.node_id, q.node_run_id,
		        q.binding_version, q.target_session_key, q.created_at
		 FROM message_queue q WHERE q.task_id = ? AND q.target_kind = ? ORDER BY q.seq ASC, q.id ASC`,
		taskID, MessageTargetNode)
	if err != nil {
		return nil, err
	}
	for qrows.Next() {
		var r row
		if err := qrows.Scan(&r.msgID, &r.rowTaskID, &r.key, &r.state, &r.runID, &r.nodeID, &r.nodeRunID,
			&r.version, &r.sessionKey, &r.created); err != nil {
			qrows.Close()
			return nil, err
		}
		rows = append(rows, r)
	}
	if err := qrows.Err(); err != nil {
		qrows.Close()
		return nil, err
	}
	qrows.Close()

	items := make([]ContinueRequest, 0, len(rows))
	for _, r := range rows {
		at := parseDBTime(r.created)
		items = append(items, ContinueRequest{
			RequestID: r.msgID, TaskID: r.rowTaskID, CommentID: strings.TrimPrefix(r.key, "node:"),
			Status: commentStatusFromState(MessageState(r.state)),
			// RunflowNodeID 对外一直是一次 attempt 的 runflow_nodes.id。node_run_id
			// 记着它；存量行没记才按图节点反查。
			RunflowNodeID: commentQueueAttemptID(r.nodeRunID, func() string {
				return commentQueueRunflowNodeTx(ctx, s.db, r.runID, r.nodeID, r.version, r.sessionKey)
			}),
			SessionKey: r.sessionKey, CreatedAt: at, UpdatedAt: at,
		})
	}
	return items, nil
}
