package kanban

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// ProjectInboxStore 持久化收件索引与回执。所有写入都经本包事务：任务留言的
// Queue 入队/确认消费通过 MessageQueueStore.WithTx 复用同一 SQL 事务，
// 不存在收件行已落库而队列未入队（或反之）的半提交状态。
type ProjectInboxStore struct {
	db   *sql.DB
	exec messageQueueExecer
	tx   *sql.Tx
	now  func() time.Time
}

var (
	projectInboxMigrateMu sync.Mutex
	projectInboxMigrated  = map[*sql.DB]struct{}{}
)

func NewProjectInboxStore(db *sql.DB) *ProjectInboxStore {
	return &ProjectInboxStore{db: db, exec: db, now: time.Now}
}

// ProjectInbox 供 TaskStore 复用其数据库连接与时钟。
func (s *TaskStore) ProjectInbox() *ProjectInboxStore {
	store := NewProjectInboxStore(s.db)
	if s.now != nil {
		store.now = s.now
	}
	return store
}

// WithTx 返回复用调用方事务的收件索引视图。调用方提交事务后才可把返回的
// 收据对外发送；事务回滚时收件行与队列变更一并回滚。
func (i *ProjectInboxStore) WithTx(tx *sql.Tx) *ProjectInboxStore {
	now := time.Now
	if i != nil && i.now != nil {
		now = i.now
	}
	view := &ProjectInboxStore{exec: tx, tx: tx, now: now}
	if i != nil {
		view.db = i.db
	}
	return view
}

func (i *ProjectInboxStore) clockNow() time.Time {
	if i != nil && i.now != nil {
		return i.now().UTC()
	}
	return time.Now().UTC()
}

func (i *ProjectInboxStore) ensureSchema() error {
	if i == nil || i.db == nil || i.exec == nil {
		return errors.New("project inbox: store not initialized")
	}
	if i.tx != nil {
		if _, err := i.tx.Exec(schemaProjectInboxDDL); err != nil {
			return fmt.Errorf("project inbox: ensure schema in tx: %w", err)
		}
		return nil
	}
	projectInboxMigrateMu.Lock()
	_, done := projectInboxMigrated[i.db]
	projectInboxMigrateMu.Unlock()
	if done {
		return nil
	}
	if _, err := i.db.Exec(schemaProjectInboxDDL); err != nil {
		return fmt.Errorf("project inbox: ensure schema: %w", err)
	}
	projectInboxMigrateMu.Lock()
	projectInboxMigrated[i.db] = struct{}{}
	projectInboxMigrateMu.Unlock()
	return nil
}

func (i *ProjectInboxStore) inTxResult(
	ctx context.Context,
	fn func(tx *sql.Tx) (ProjectInboxReceipt, bool, error),
) (ProjectInboxReceipt, bool, error) {
	if i == nil || i.exec == nil {
		return ProjectInboxReceipt{}, false, errors.New("project inbox: store not initialized")
	}
	if i.tx != nil {
		return fn(i.tx)
	}
	tx, err := i.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectInboxReceipt{}, false, fmt.Errorf("project inbox: begin tx: %w", err)
	}
	defer tx.Rollback()
	receipt, flag, err := fn(tx)
	if err != nil {
		return ProjectInboxReceipt{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return ProjectInboxReceipt{}, false, fmt.Errorf("project inbox: commit: %w", err)
	}
	return receipt, flag, nil
}

func (i *ProjectInboxStore) runTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	if i == nil || i.exec == nil {
		return errors.New("project inbox: store not initialized")
	}
	if i.tx != nil {
		return fn(i.tx)
	}
	tx, err := i.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("project inbox: begin tx: %w", err)
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("project inbox: commit: %w", err)
	}
	return nil
}

func (i *ProjectInboxStore) queueTx(tx *sql.Tx) *MessageQueueStore {
	q := NewMessageQueueStore(i.db).WithTx(tx)
	if i.now != nil {
		q.now = i.now
	}
	return q
}

type projectInboxRow struct {
	receipt               ProjectInboxReceipt
	body                  string
	payloadJSON           string
	queueTargetKind       string
	queueRunflowID        string
	queueNodeID           string
	queueNodeRunID        string
	queueBindingVersion   int64
	queueTargetSessionKey string
}

func scanProjectInboxRow(scan func(dest ...any) error) (projectInboxRow, error) {
	var row projectInboxRow
	var state, received, consumed, processed, revoked string
	if err := scan(
		&row.receipt.RequestID, &row.receipt.RootID, &row.receipt.ProjectID,
		&row.receipt.SessionKey, &row.receipt.TaskID, &row.receipt.PayloadHash,
		&row.body, &row.payloadJSON, &row.receipt.BindingVersion, &state,
		&row.receipt.TurnID, &row.receipt.ProcessEvidence, &row.receipt.RevokeReason,
		&row.receipt.QueueMessageID, &row.queueTargetKind, &row.queueRunflowID,
		&row.queueNodeID, &row.queueNodeRunID, &row.queueBindingVersion,
		&row.queueTargetSessionKey, &received, &consumed, &processed, &revoked,
	); err != nil {
		return projectInboxRow{}, err
	}
	row.receipt.State = ProjectInboxState(state)
	row.receipt.ReceivedAt = parseProjectTime(received)
	row.receipt.ConsumedAt = parseProjectTime(consumed)
	row.receipt.ProcessedAt = parseProjectTime(processed)
	row.receipt.RevokedAt = parseProjectTime(revoked)
	return row, nil
}

func loadProjectInboxRow(ctx context.Context, q messageQueueExecer, requestID string) (projectInboxRow, error) {
	row := q.QueryRowContext(ctx, `SELECT `+projectInboxColumns+` FROM project_inbox_messages WHERE request_id = ?`, requestID)
	loaded, err := scanProjectInboxRow(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return projectInboxRow{}, fmt.Errorf("%w: %s", ErrProjectInboxNotFound, requestID)
	}
	if err != nil {
		return projectInboxRow{}, fmt.Errorf("project inbox: load request: %w", err)
	}
	return loaded, nil
}

// Receive 持久化请求并返回回执；回执只在事务提交后返回给调用方。
//
// 同一 request_id 同一载荷返回原收据（created=false，不重复入队）；
// 同一 request_id 不同载荷返回 ErrProjectInboxConflict。带 Queue 的任务
// 留言与 message_queue 入队同事务；普通会话没有 Queue，也不会生成 task_id。
func (i *ProjectInboxStore) Receive(ctx context.Context, req ProjectInboxRequest) (ProjectInboxReceipt, bool, error) {
	normalized, hash, err := normalizeProjectInboxRequest(req)
	if err != nil {
		return ProjectInboxReceipt{}, false, err
	}
	if err := i.ensureSchema(); err != nil {
		return ProjectInboxReceipt{}, false, err
	}
	return i.inTxResult(ctx, func(tx *sql.Tx) (ProjectInboxReceipt, bool, error) {
		if existing, loadErr := loadProjectInboxRow(ctx, tx, normalized.RequestID); loadErr == nil {
			if existing.receipt.PayloadHash != hash {
				return ProjectInboxReceipt{}, false, fmt.Errorf("%w: %s", ErrProjectInboxConflict, normalized.RequestID)
			}
			return existing.receipt, false, nil
		} else if !errors.Is(loadErr, ErrProjectInboxNotFound) {
			return ProjectInboxReceipt{}, false, loadErr
		}

		var queueID, queueKind, queueRunflow, queueNode, queueNodeRun string
		var queueBinding int64
		var queueSession string
		if normalized.Queue != nil {
			queued, _, err := i.queueTx(tx).Enqueue(ctx, *normalized.Queue)
			if err != nil {
				if errors.Is(err, ErrQueuedMessageConflict) {
					return ProjectInboxReceipt{}, false, fmt.Errorf("%w: %w", ErrProjectInboxConflict, err)
				}
				return ProjectInboxReceipt{}, false, fmt.Errorf("project inbox: enqueue task message: %w", err)
			}
			queueID = queued.ID
			queueKind = queued.TargetKind
			queueRunflow = queued.RunflowID
			queueNode = queued.NodeID
			queueNodeRun = queued.NodeRunID
			queueBinding = queued.BindingVersion
			queueSession = queued.TargetSessionKey
		}
		now := i.clockNow()
		res, err := tx.ExecContext(ctx, `
INSERT INTO project_inbox_messages (
  request_id, root_id, project_id, session_key, task_id, payload_hash, body, payload_json,
  binding_version, state, turn_id, process_evidence, revoke_reason, queue_message_id,
  queue_target_kind, queue_runflow_id, queue_node_id, queue_node_run_id,
  queue_binding_version, queue_target_session_key, received_at, consumed_at,
  processed_at, revoked_at
) VALUES (?,?,?,?,?,?,?,?,?,'received','','','',?,?,?,?,?,?,?,?,'','','')
ON CONFLICT(request_id) DO NOTHING`,
			normalized.RequestID, normalized.Scope.RootID, normalized.Scope.ProjectID,
			normalized.Scope.SessionKey, normalized.Scope.TaskID, hash, normalized.Body,
			normalized.PayloadJSON, normalized.BindingVersion, queueID, queueKind, queueRunflow,
			queueNode, queueNodeRun, queueBinding, queueSession, formatProjectTime(now))
		if err != nil {
			return ProjectInboxReceipt{}, false, fmt.Errorf("project inbox: insert request: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return ProjectInboxReceipt{}, false, fmt.Errorf("project inbox: insert affected: %w", err)
		}
		if affected > 0 {
			return ProjectInboxReceipt{
				RequestID: normalized.RequestID, RootID: normalized.Scope.RootID,
				ProjectID: normalized.Scope.ProjectID, SessionKey: normalized.Scope.SessionKey,
				TaskID: normalized.Scope.TaskID, PayloadHash: hash,
				BindingVersion: normalized.BindingVersion, State: ProjectInboxReceived,
				QueueMessageID: queueID, ReceivedAt: now,
			}, true, nil
		}
		// 并发重复入站：按请求号重新读取原记录并做载荷比较，不重新入队。
		existing, loadErr := loadProjectInboxRow(ctx, tx, normalized.RequestID)
		if loadErr != nil {
			return ProjectInboxReceipt{}, false, loadErr
		}
		if existing.receipt.PayloadHash != hash {
			return ProjectInboxReceipt{}, false, fmt.Errorf("%w: %s", ErrProjectInboxConflict, normalized.RequestID)
		}
		return existing.receipt, false, nil
	})
}

// Consume 把收到的请求关联到送入的 turn，并在同一事务里确认消费任务队列行。
// 重复确认（含跨节点重复投递）幂等返回原收据、不产生第二个 turn；换绑后的
// 目标或终态撤权的请求被拒绝且不改变任何状态。
func (i *ProjectInboxStore) Consume(ctx context.Context, input ProjectInboxConsume) (ProjectInboxReceipt, bool, error) {
	input.RequestID = strings.TrimSpace(input.RequestID)
	input.TurnID = strings.TrimSpace(input.TurnID)
	target := normalizeProjectInboxTarget(input.Target)
	if input.RequestID == "" {
		return ProjectInboxReceipt{}, false, projectInboxInvalid("request id required")
	}
	if input.TurnID == "" {
		return ProjectInboxReceipt{}, false, projectInboxInvalid("turn id required")
	}
	if err := validateProjectInboxTarget(target); err != nil {
		return ProjectInboxReceipt{}, false, err
	}
	if err := i.ensureSchema(); err != nil {
		return ProjectInboxReceipt{}, false, err
	}
	return i.inTxResult(ctx, func(tx *sql.Tx) (ProjectInboxReceipt, bool, error) {
		row, err := loadProjectInboxRow(ctx, tx, input.RequestID)
		if err != nil {
			return ProjectInboxReceipt{}, false, err
		}
		if !sameProjectInboxTarget(row.receipt, target) {
			return ProjectInboxReceipt{}, false, fmt.Errorf("%w: %s", ErrProjectInboxTargetMismatch, input.RequestID)
		}
		switch row.receipt.State {
		case ProjectInboxConsumed, ProjectInboxProcessed:
			return row.receipt, false, nil
		case ProjectInboxRevoked:
			return ProjectInboxReceipt{}, false, fmt.Errorf("%w: %s", ErrProjectInboxRevoked, input.RequestID)
		case ProjectInboxReceived:
		default:
			return ProjectInboxReceipt{}, false, projectInboxInvalid("unknown inbox state %q", row.receipt.State)
		}
		now := i.clockNow()
		res, err := tx.ExecContext(ctx, `
UPDATE project_inbox_messages
SET state='consumed', turn_id=?, consumed_at=?
WHERE request_id=? AND state='received'`,
			input.TurnID, formatProjectTime(now), input.RequestID)
		if err != nil {
			return ProjectInboxReceipt{}, false, fmt.Errorf("project inbox: mark consumed: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return ProjectInboxReceipt{}, false, fmt.Errorf("project inbox: mark consumed affected: %w", err)
		}
		if affected == 0 {
			return ProjectInboxReceipt{}, false, fmt.Errorf("project inbox: consume race for %s", input.RequestID)
		}
		if row.receipt.QueueMessageID != "" {
			if err := i.confirmQueueConsumed(ctx, tx, row); err != nil {
				return ProjectInboxReceipt{}, false, err
			}
		}
		row.receipt.State = ProjectInboxConsumed
		row.receipt.TurnID = input.TurnID
		row.receipt.ConsumedAt = now
		return row.receipt, true, nil
	})
}

func (i *ProjectInboxStore) confirmQueueConsumed(ctx context.Context, tx *sql.Tx, row projectInboxRow) error {
	q := i.queueTx(tx)
	queueTarget := MessageTarget{
		TaskID: row.receipt.TaskID, Kind: row.queueTargetKind,
		RunflowID: row.queueRunflowID, NodeID: row.queueNodeID,
		SessionKey: row.queueTargetSessionKey, BindingVersion: row.queueBindingVersion,
	}
	confirmed, err := q.ConfirmConsumed(ctx, row.receipt.QueueMessageID, queueTarget)
	if err != nil {
		return fmt.Errorf("project inbox: confirm queue consumed: %w", err)
	}
	if confirmed {
		return nil
	}
	// 队列行已被既有路径消费是允许的；仍存在但不匹配则说明目标已换绑，回滚。
	if _, getErr := q.GetMessage(ctx, row.receipt.QueueMessageID); getErr == nil {
		return fmt.Errorf("%w: queue message %s target changed", ErrProjectInboxTargetMismatch, row.receipt.QueueMessageID)
	} else if !errors.Is(getErr, ErrMessageNotFound) {
		return fmt.Errorf("project inbox: inspect queue message: %w", getErr)
	}
	return nil
}
