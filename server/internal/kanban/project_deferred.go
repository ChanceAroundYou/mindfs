package kanban

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

const projectDeferredRequestPrefix = "deferred-reconcile:"

func projectDeferredSource(request string) (string, bool) {
	if !strings.HasPrefix(request, projectDeferredRequestPrefix) {
		return "", false
	}
	id, snapshot, ok := strings.Cut(strings.TrimPrefix(request, projectDeferredRequestPrefix), ":")
	return id, ok && id != "" && snapshot != ""
}

const deferredSummary = "核对任务当前状态"

func deferredRequest(id, task string, seq int64) string {
	return projectDeferredRequestPrefix + id + ":" + projectPayloadHash(task) + ":" + strconv.FormatInt(seq, 10)
}

// Only a new user input relevant to this task can invalidate its reconciliation.
// Reopen the original event and retire this attempt atomically.
func supersedeDeferred(ctx context.Context, tx *sql.Tx, b ProjectContext, id string, msg ProjectDialogMessage, task string) error {
	res, err := tx.ExecContext(ctx, `UPDATE project_dialog_messages SET state='superseded_by_input'
 WHERE id=? AND state='recorded' AND EXISTS(SELECT 1 FROM project_dialog_messages u
 WHERE u.root_id=? AND u.project_id=? AND u.context_key=? AND u.owner_id=? AND u.origin=? AND u.seq>?
 AND (u.timeline<>'task-instruction' OR u.source='task:'||?))`, msg.ID, b.RootID, b.ProjectID, b.ContextKey, b.OwnerID, ProjectDialogOriginUser, msg.Sequence, task)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE project_dialog_messages SET state='deferred_by_input'
 WHERE id=? AND root_id=? AND project_id=? AND context_key=? AND owner_id=? AND state='handed_off'`, id, b.RootID, b.ProjectID, b.ContextKey, b.OwnerID)
	return err
}

type deferredWork struct {
	task string
	seq  int64
	more bool
}

// deferredEligibility is checked inside the same transaction that enqueues a
// reconciliation. It deliberately requires positive evidence of an answer.
func deferredEligibility(ctx context.Context, tx *sql.Tx, b ProjectContext, id string, boundary int64, target string) (work deferredWork, err error) {
	m, err := scanProjectDialogMessage(tx.QueryRowContext(ctx, projectDialogSelect+` WHERE id=? AND root_id=? AND project_id=? AND context_key=? AND owner_id=? AND (state='deferred_by_input' OR (? > 0 AND state='handed_off'))`, id, b.RootID, b.ProjectID, b.ContextKey, b.OwnerID, boundary))
	if err != nil {
		return work, err
	}
	request, ok := projectTaskEventRequestID(m)
	if !ok || strings.HasPrefix(request, projectDeferredRequestPrefix) {
		return work, sql.ErrNoRows
	}
	row, err := loadProjectInboxRow(ctx, tx, request)
	if err != nil {
		return work, err
	}
	if projectTaskEventBindingMatches(row, m, b) != nil || row.receipt.State != ProjectInboxProcessed || row.receipt.TurnID != "dialog:"+id || row.receipt.ProcessEvidence != projectTaskEventEvidence(id) {
		return work, sql.ErrNoRows
	}
	payload, err := parseProjectTaskEventPayload(row.payloadJSON)
	if err != nil {
		return work, err
	}

	seen := map[string]bool{}
	for _, ev := range payload.Events {
		if seen[ev.TaskID] || target != "" && ev.TaskID != target {
			continue
		}
		seen[ev.TaskID] = true
		var valid bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks t
 JOIN project_task_routes r ON r.task_id=t.id AND r.root_id=t.root_id
 WHERE t.root_id=? AND t.id=? AND t.status NOT IN ('success','cancelled','fail','paused')
 AND t.archived_at='' AND r.project_id=? AND r.phase='active'
 AND r.binding_revision=? AND r.root_instance=? AND r.owner_id=? AND r.node_id=?
 AND r.owner_side='project')`, b.RootID, ev.TaskID, b.ProjectID, b.Revision, b.RootInstance, b.OwnerID, b.NodeID).Scan(&valid)
		if err != nil {
			return work, err
		}
		if !valid {
			continue
		}
		if boundary == 0 {
			// A previous handoff for another card in the same batch is independent.
			prefix := projectTaskEventClientMessageID(projectDeferredRequestPrefix + id + ":" + projectPayloadHash(ev.TaskID) + ":")
			var queued bool
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_dialog_messages
 WHERE root_id=? AND project_id=? AND context_key=? AND owner_id=? AND origin=?
 AND substr(client_message_id,1,?)=? AND state<>'superseded_by_input')`,
				b.RootID, b.ProjectID, b.ContextKey, b.OwnerID, ProjectDialogOriginEvent, len(prefix), prefix).Scan(&queued)
			if err != nil {
				return work, err
			}
			if queued {
				continue
			}
			if work.task != "" {
				work.more = true
				break
			}
		}
		var n, bad int
		var seq int64
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(seq),0),COALESCE(SUM(CASE WHEN state='processed' AND verified THEN 0 ELSE 1 END),0) FROM (
 SELECT m.seq,i.state,(r.reply_id='answer:'||m.id AND r.kind='say' AND trim(r.body)<>'' AND i.turn_id=i.request_id) verified,
 ROW_NUMBER() OVER(PARTITION BY m.source,m.timeline ORDER BY m.seq DESC) AS ord
 FROM project_dialog_messages m LEFT JOIN project_inbox_messages i ON i.request_id='dialog:'||m.id AND i.root_id=m.root_id AND i.project_id=m.project_id AND i.session_key=? AND i.binding_version=? AND i.task_id='' AND i.body=m.body
 LEFT JOIN router_reply_ledger r ON r.root_id=m.root_id AND r.scope_key=? AND r.reply_id=i.process_evidence AND r.message_id=m.id AND r.turn_id='dialog:'||m.id AND r.turn_kind='user'
 WHERE m.root_id=? AND m.project_id=? AND m.context_key=? AND m.owner_id=? AND m.origin=?
 AND (m.timeline<>'task-instruction' OR m.source='task:'||?)
 ) WHERE ord=1 OR state='received'`, b.SessionKey, b.Revision, projectDialogScopeKey(b.ProjectID, b.ContextKey), b.RootID, b.ProjectID, b.ContextKey, b.OwnerID, ProjectDialogOriginUser, ev.TaskID).Scan(&n, &seq, &bad)
		if err != nil {
			return work, err
		}
		if n == 0 || bad != 0 || (boundary > 0 && seq > boundary) {
			work.more = true
			continue
		}
		work.task, work.seq = ev.TaskID, seq
		if boundary > 0 {
			break
		}
	}
	if work.task == "" {
		return work, sql.ErrNoRows
	}
	return work, nil
}

// Revalidate a synthetic event at consumption and at the write boundary.
func checkDeferredEvent(ctx context.Context, tx *sql.Tx, b ProjectContext, msg ProjectDialogMessage, request string, events []projectTaskEventPayloadEvent) (bool, error) {
	id, ok := projectDeferredSource(request)
	if !ok || len(events) != 1 || events[0] != (projectTaskEventPayloadEvent{TaskID: events[0].TaskID, Reason: "deferred_reconcile", Summary: deferredSummary}) {
		return false, nil
	}
	task := events[0].TaskID
	work, err := deferredEligibility(ctx, tx, b, id, msg.Sequence, task)
	if errors.Is(err, sql.ErrNoRows) {
		return false, supersedeDeferred(ctx, tx, b, id, msg, task)
	}
	return err == nil && request == deferredRequest(id, task, work.seq), err
}

func (rs *RouterService) enqueueDeferredProjectEvent(ctx context.Context, store *TaskStore, b ProjectContext) (bool, error) {
	rows, err := store.db.QueryContext(ctx, `SELECT id FROM project_dialog_messages WHERE root_id=? AND project_id=? AND context_key=? AND owner_id=? AND origin=? AND state='deferred_by_input' ORDER BY seq`, b.RootID, b.ProjectID, b.ContextKey, b.OwnerID, ProjectDialogOriginEvent)
	if err != nil {
		return false, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return false, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		// The payload is reconstructed twice; the transactional check verifies it
		// has not changed before the new receipt is inserted.
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			return false, err
		}
		work, err := deferredEligibility(ctx, tx, b, id, 0, "")
		tx.Rollback()
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, err
		}
		batch := TaskWakeBatch{RootID: b.RootID, RequestID: deferredRequest(id, work.task, work.seq),
			Events: []TaskWakeEvent{{TaskID: work.task, Reason: "deferred_reconcile", Summary: deferredSummary}}}
		_, created, err := rs.service.postProjectTaskEvent(ctx, b, batch, func(tx *sql.Tx) error {
			checked, err := deferredEligibility(ctx, tx, b, id, 0, "")
			if err != nil {
				return err
			}
			if work != checked {
				return sql.ErrNoRows
			}
			if work.more {
				return nil
			}
			_, err = tx.ExecContext(ctx, `UPDATE project_dialog_messages SET state='handed_off'
 WHERE id=? AND state='deferred_by_input'`, id)
			return err
		})
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, err
		}
		return created, nil
	}
	return false, nil
}
