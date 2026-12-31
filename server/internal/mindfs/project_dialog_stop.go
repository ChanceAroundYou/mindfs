package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

const projectDialogUserStop = "user_stopped"

// Only look up an existing lane. A read or stop must not start a router.
func (s *Service) workspaceTurn(c ProjectContext) *ProjectContextTurn {
	return s.workspaceLane(c, false)
}

func (s *Service) workspaceLane(c ProjectContext, background bool) *ProjectContextTurn {
	s.mu.Lock()
	rs := s.routers[c.RootID]
	s.mu.Unlock()
	if rs == nil {
		return nil
	}
	rs.mu.Lock()
	t := rs.projectTurns[projectRuntimeLane(c.ProjectID, c.ContextKey, background)]
	rs.mu.Unlock()
	if t == nil || t.Ref != c.Ref || t.OwnerID != c.OwnerID || t.SessionKey != c.SessionKey || t.TaskID != "" {
		return nil
	}
	return t
}

// workspaceStopTarget is independent of the visible history page. Prioritize the
// current reply, then the queue head, then a consumed input left after a restart.
func workspaceStopTarget(ctx context.Context, tx *sql.Tx, c ProjectContext, active string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `
SELECT m.id FROM project_inbox_messages i
 JOIN project_dialog_messages m ON m.id=substr(i.request_id,length('dialog:')+1)
 WHERE i.root_id=? AND i.project_id=? AND i.session_key=? AND i.task_id=''
   AND i.state IN ('received','consumed') AND i.binding_version=?
   AND i.request_id='dialog:' || m.id AND m.root_id=i.root_id AND m.project_id=i.project_id
   AND m.context_key=? AND m.owner_id=? AND m.origin=? AND m.body=i.body
 ORDER BY (i.request_id=?) DESC, (i.state='received') DESC,
   CASE WHEN i.state='received' THEN m.seq ELSE -m.seq END LIMIT 1`,
		c.RootID, c.ProjectID, c.SessionKey, c.Revision, c.ContextKey, c.OwnerID, ProjectDialogOriginUser, active).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// StopProjectDialog races the answer transaction, never the entire project.
// Once committed, a late answer cannot publish text or update the plan.
func (s *Service) StopProjectDialog(ctx context.Context, c ProjectContext, id string) error {
	if c.ContextKey != ProjectMainContextKey || id == "" || strings.TrimSpace(id) != id {
		return ErrProjectDialogResultInvalid
	}
	store, err := s.taskStore(c.RootID)
	if err != nil {
		return err
	}
	inbox := store.ProjectInbox()
	req := projectDialogInboxRequestID(id)
	stopped, err := s.closeDialogInput(ctx, inbox, c, id, projectDialogUserStop)
	if err != nil || !stopped {
		return err
	}
	// Never wait on the lane gate held by the running model, or use a session-wide interrupt.
	if turn := s.workspaceTurn(c); turn != nil && turn.TurnID == req {
		turn.mu.RLock()
		cancel := turn.cancel
		turn.mu.RUnlock()
		if cancel != nil {
			cancel()
		}
	}
	return nil
}

func stoppedDialogInput(ctx context.Context, store *TaskStore, msg ProjectDialogMessage) bool {
	if msg.Origin != ProjectDialogOriginUser {
		return false
	}
	r, err := store.ProjectInbox().GetReceipt(ctx, projectDialogInboxRequestID(msg.ID))
	return err == nil && r.State == ProjectInboxRevoked && r.RevokeReason == projectDialogUserStop
}

// Retire only the exact original receipt, process and pending input together.
// A rejection cannot dismiss a queued message or override a concurrent stop.
func (s *Service) closeDialogInput(ctx context.Context, inbox *ProjectInboxStore, c ProjectContext, id, reason string) (bool, error) {
	req := projectDialogInboxRequestID(id)
	result := ProjectDialogResult{MessageID: id}
	err := inbox.runTx(ctx, func(tx *sql.Tx) error {
		err := s.loadProjectDialogResult(ctx, tx, c, &result)
		if result.stopped && reason == projectDialogUserStop {
			return nil
		}
		if err != nil || result.State == ProjectInboxProcessed {
			return err
		}
		if reason != projectDialogUserStop && result.State != ProjectInboxConsumed {
			return ErrProjectInboxConflict
		}
		return retireDialogInputTx(ctx, tx, inbox, c, req, id, reason)
	})
	return result.State != ProjectInboxProcessed, err
}

// Callers have verified the message, its current binding and its state in tx.
func retireDialogInputTx(ctx context.Context, tx *sql.Tx, inbox *ProjectInboxStore, c ProjectContext, req, id, reason string) error {
	now := inbox.clockNow()
	res, err := tx.ExecContext(ctx, `UPDATE project_inbox_messages SET state='revoked', revoke_reason=?, revoked_at=?
 WHERE request_id=? AND (state='received' OR (state='consumed' AND turn_id=request_id))`,
		reason, formatProjectTime(now), req)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return ErrProjectInboxConflict
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM project_dialog_process WHERE request_id=?", req); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE router_pending_user_inputs SET state='cancelled', updated_at=?
 WHERE root_id=? AND scope_key=? AND message_id=? AND state='pending'`, formatRouterReplyTime(now), c.RootID, projectDialogScopeKey(c.ProjectID, c.ContextKey), id)
	return err
}
