package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// commentFixture 是恢复/兼容测试要造的「一条还没消费的留言」。字段沿用旧
// ContinueRequestRecord 的名字，减少调用点改写；数据落在 message_queue 上。
type commentFixture struct {
	ID             string
	TaskID         string
	CommentID      string
	RootID         string
	RunflowNodeID  string
	SessionKey     string
	Message        string
	Author         string
	WorkflowChoice string
	Status         string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// newCommentStore 建一个临时库上的 TaskStore，供恢复与队列测试使用。
func newCommentStore(t *testing.T) *TaskStore {
	t.Helper()
	root := fs.NewRootInfo("comment-test-root", "comment-test-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// 恢复类测试的留言需要一个真实任务（队列行要填 root_id）。
	if _, err := store.CreateTask(context.Background(), Task{ID: "t1", RootID: root.ID, Status: StatusPending},
		TaskEvent{ID: "t1-event", TaskID: "t1", Type: "created"}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return store
}

// recordCommentForTest 把一条留言写进 message_queue 的 node 通道（必要时先补
// task_activities 行，正文的唯一来源在那里）。
func recordCommentForTest(ctx context.Context, t *testing.T, store *TaskStore, rec commentFixture) (commentFixture, error) {
	if rec.Status == "" {
		rec.Status = ContinueRequestQueued
	}
	if rec.CommentID == "" {
		rec.CommentID = rec.ID
	}
	if rec.ID == "" {
		rec.ID = fmt.Sprintf("mq-%s", rec.CommentID)
	}
	now := time.Now().UTC()
	rec.CreatedAt, rec.UpdatedAt = now, now
	if rec.RootID == "" {
		var rootID string
		if err := store.db.QueryRowContext(ctx, `SELECT root_id FROM tasks WHERE id=?`, rec.TaskID).Scan(&rootID); err != nil {
			return commentFixture{}, err
		}
		rec.RootID = rootID
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT OR IGNORE INTO task_activities(id, task_id, type, author, role, body, created_at, updated_at)
VALUES (?, ?, 'comment', ?, 'user', ?, ?, ?)`,
		rec.CommentID, rec.TaskID, rec.Author, rec.Message,
		now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
		return commentFixture{}, err
	}
	state := MessageStateQueued
	if mapped, ok := commentStateFromStateToQueue(rec.Status); ok {
		state = mapped
	}
	// 队列目标存图节点 id，且必须「全绑」——没有 run 就绑不上。测试给的节点 id
	// 往往还没有真实 attempt，这里就地建一个 run + attempt 顶上。
	runflowID, nodeID := "", ""
	if rec.RunflowNodeID != "" {
		var g string
		err := store.db.QueryRowContext(ctx,
			`SELECT run_id || char(31) || node_id FROM runflow_nodes WHERE id=?`, rec.RunflowNodeID).Scan(&g)
		if err != nil {
			runflowID, nodeID = seedCommentAttempt(t, store, rec.TaskID, rec.RunflowNodeID, rec.SessionKey)
		} else {
			parts := strings.SplitN(g, "\x1f", 2)
			runflowID, nodeID = parts[0], parts[1]
		}
	}
	queue := store.MessageQueue()
	if _, _, err := queue.Enqueue(ctx, QueuedMessage{
		ID: commentQueueID(rec.CommentID), RootID: rec.RootID, TaskID: rec.TaskID,
		RunflowID: runflowID, TargetKind: MessageTargetNode, NodeID: nodeID,
		TargetSessionKey: rec.SessionKey, State: state,
		Body: rec.Message, IdempotencyKey: commentQueueKey(rec.CommentID),
		CreatedAt: now,
	}); err != nil {
		return commentFixture{}, err
	}
	return rec, nil
}

// commentStateFromStateToQueue 把旧测试用的状态名折成队列 state。
func commentStateFromStateToQueue(status string) (MessageState, bool) {
	switch status {
	case ContinueRequestQueued:
		return MessageStateQueued, true
	case ContinueRequestPendingPhase:
		return MessageStatePendingPhase, true
	case ContinueRequestNeedsUser:
		return MessageStateNeedsUser, true
	case ContinueRequestBlocked:
		return MessageStateBlocked, true
	case CommentStatusUnknown:
		return MessageStateUnknown, true
	default:
		return "", false
	}
}

// getCommentForTest 按留言 id 取队列里的留言，供恢复与状态断言使用。
// RunflowNodeID 报的是这条留言绑到的那次 attempt（runflow_nodes.id），与
// ContinueRequest 对外一直报的身份一致；存量行没记 node_run_id 时反查兜底。
func getCommentForTest(ctx context.Context, store *TaskStore, commentID string) (commentFixture, error) {
	msg, err := store.MessageQueue().GetMessage(ctx, commentQueueID(commentID))
	if err != nil {
		if errors.Is(err, ErrMessageNotFound) || errors.Is(err, sql.ErrNoRows) {
			return commentFixture{}, ErrCommentNotFound
		}
		return commentFixture{}, err
	}
	return commentFixture{
		ID: msg.ID, TaskID: msg.TaskID, CommentID: strings.TrimPrefix(strings.TrimPrefix(msg.IdempotencyKey, "node:"), ""),
		RunflowNodeID: commentQueueAttemptID(msg.NodeRunID, func() string {
			return commentQueueRunflowNodeTx(ctx, store.db, msg.RunflowID, msg.NodeID, msg.BindingVersion, msg.TargetSessionKey)
		}),
		SessionKey: msg.TargetSessionKey, Message: msg.Body,
		Status: commentStatusFromState(msg.State), CreatedAt: msg.CreatedAt, UpdatedAt: msg.CreatedAt,
	}, nil
}

// seedCommentAttempt 给 fixture 的节点 id 造一行 runflow_nodes，session 直接绑上。
// 返回 (run_id, 图节点 id)。
//
// 刻意不建 runflows / task_execution_engines 行：恢复用例要的是「有一条绑好
// session 的留言」，不是「有一个会被 driver 重排的 Run」。建了 engine 行，
// recoverRunflowsOnStartup 会把它唤醒并把任务推到 running，用例断言就被带跑了。
func seedCommentAttempt(t *testing.T, store *TaskStore, taskID, nodeRunID, sessionKey string) (string, string) {
	t.Helper()
	runID := "run-" + taskID
	now := time.Now().UTC()
	_, err := store.db.ExecContext(context.Background(),
		`INSERT OR IGNORE INTO runflow_nodes (id, run_id, node_id, status, session_key, created_at, updated_at)
		 VALUES (?, ?, 'n', ?, ?, ?, ?)`,
		nodeRunID, runID, RunflowNodeRunning, sessionKey, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	if err != nil {
		t.Fatalf("seed attempt %s: %v", nodeRunID, err)
	}
	return runID, "n"
}
