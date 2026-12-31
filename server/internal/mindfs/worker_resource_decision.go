package mindfs

import (
	"context"
	"reflect"
	"strings"
)

func resourceDecision(ctx context.Context, t *ProjectContextTurn, store *TaskStore, a projectCloseoutArgs) (string, error) {
	m := a.Management
	expected := projectCloseoutArgs{ActionSeq: a.ActionSeq, TaskID: a.TaskID, Management: &projectManagement{Op: m.Op, RequestID: m.RequestID, Entry: m.Entry}}
	if !reflect.DeepEqual(a, expected) || !strings.HasPrefix(m.RequestID, "resource-") || strings.TrimSpace(m.Entry) == "" || len(m.Entry) > 1024 || !t.LiveProjectOwner(ctx) {
		return "", ErrProjectActionNotAuthorized
	}
	if _, sensitive := redactRouterReadContent(m.Entry); sensitive {
		return "", ErrRouterReadSensitive
	}
	scope, before, err := resourceReceipt(ctx, store.db, m.RequestID)
	b := projectDialogMainBinding(t)
	if err != nil || scope.Main != b || scope.Worker.TaskID != a.TaskID || scope.Worker.UserID != t.holder.service.ApprovalUser() {
		return "", ErrProjectActionNotAuthorized
	}
	state := map[string]string{"allow_resource": "allowed", "deny_resource": "denied", "revoke_resource": "revoked"}[m.Op]
	if state == "" {
		return "", ErrProjectActionSubmitInvalid
	}
	if before.State == state && before.Reason == m.Entry {
		return marshalRouterToolJSON(before)
	}
	if !(before.State == "pending" && (state == "allowed" || state == "denied") || before.State == "allowed" && state == "revoked") {
		return "", ErrProjectActionSubmitConflict
	}
	if state == "allowed" {
		target, root, err := t.holder.service.resolveResourceTarget(ctx, b, scope.Target.ProjectID)
		if err != nil || scope.Target != target || scope.RootVersion != projectPayloadHash(root) {
			return "", ErrProjectActionNotAuthorized
		}
	}
	decision := workerResourceDecision{State: state, Turn: t.TurnID, Reason: m.Entry}
	if state == "revoked" {
		decision.AllowedBy = before.Turn
	}
	next, _ := jsonMarshal(decision)
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE project_target_receipts SET receipt_json=?
 WHERE request_id=? AND kind=? AND json_extract(receipt_json,'$.state')=?
 AND EXISTS(SELECT 1 FROM project_inbox_messages WHERE root_id=? AND project_id=? AND session_key=? AND task_id='' AND turn_id=? AND state='consumed' AND binding_version=?)`, next, m.RequestID, resourceKind, before.State, b.RootID, b.ProjectID, b.SessionKey, t.TurnID, b.Revision)
	if err != nil {
		return "", err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return "", ErrProjectActionSubmitConflict
	}
	if state == "allowed" {
		if err := scope.valid(ctx, tx); err != nil {
			return "", err
		}
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return next, nil
}
