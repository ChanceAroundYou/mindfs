package kanban

import (
	"context"
	"database/sql"
	"time"
)

// Only callers with an isolated, idempotent receipt transaction may use this.
// Restart the DB snapshot after a busy upgrade. Never repeat a tool or model call.
func retryDialogReceipt(ctx context.Context, write func() error) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := write()
		if !isTaskDBBusy(err) || attempt == 3 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After((20 * time.Millisecond) << attempt):
		}
	}
}

func writeDialogReceipt(ctx context.Context, inbox *ProjectInboxStore, write func(*sql.Tx) error) error {
	return retryDialogReceipt(ctx, func() error { return inbox.runTx(ctx, write) })
}

const dialogProviderUnavailable = "provider_unavailable"

// A failed provider request may follow successful tools. Attach a diagnostic
// only to the original, unresolved receipt, without changing its disposition.
func recordDialogProviderFailure(ctx context.Context, store *TaskStore, c ProjectContext, msg ProjectDialogMessage) error {
	return retryDialogReceipt(ctx, func() error {
		_, err := store.db.ExecContext(ctx, `UPDATE project_dialog_messages SET state=?
 WHERE id=? AND root_id=? AND project_id=? AND owner_id=? AND context_key=? AND origin=? AND state='recorded'
 AND EXISTS (SELECT 1 FROM project_inbox_messages i WHERE i.request_id='dialog:'||project_dialog_messages.id
 AND i.turn_id=i.request_id AND i.state='consumed' AND i.root_id=project_dialog_messages.root_id
 AND i.project_id=project_dialog_messages.project_id AND i.body=project_dialog_messages.body
 AND i.task_id='' AND i.session_key=? AND i.binding_version=?)`, dialogProviderUnavailable, msg.ID, c.RootID, c.ProjectID, c.OwnerID, c.ContextKey, ProjectDialogOriginUser, c.SessionKey, c.Revision)
		return err
	})
}
