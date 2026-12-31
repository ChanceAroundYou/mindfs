package mindfs

import (
	"context"
	"errors"
	"strings"
)

// A processed wake is evidence of an internal turn only. A user reply is
// attested separately by the reply ledger. Neither proves client delivery.
func projectMessageReceipt(ctx context.Context, svc *Service, s *TaskStore, b ProjectContext, id string, out map[string]any) error {
	id = strings.TrimPrefix(strings.TrimSpace(id), "dialog:")
	if id == "" || b.ContextKey != ProjectMainContextKey || b.TaskID != "" || b.RootID != s.root.ID {
		return ErrProjectDialogResultInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, found, err := lookupProjectContext(ctx, tx, b.RootID, b.ProjectID, b.ContextKey)
	if err != nil || !found || current != b {
		return ErrProjectDialogResultTargetMismatch
	}
	m, err := scanProjectDialogMessage(tx.QueryRowContext(ctx, projectDialogSelect+` WHERE id=? AND root_id=? AND project_id=? AND context_key=? AND owner_id=?`, id, b.RootID, b.ProjectID, b.ContextKey, b.OwnerID))
	if err != nil {
		return ErrProjectDialogResultNotFound
	}
	out["message_id"], out["origin"], out["submitted_at"] = m.ID, m.Origin, m.CreatedAt
	out["user_delivery"], out["user_read"], out["authorization"] = "unknown", "unknown", "none"
	if m.Origin == ProjectDialogOriginUser {
		if m.Source != "workspace" || m.Timeline != "project-main" {
			return ErrProjectDialogResultInvalid
		}
		result := ProjectDialogResult{MessageID: m.ID}
		if err := svc.readProjectDialogResult(ctx, tx, b, &result, false); err != nil {
			if errors.Is(err, ErrProjectInboxRevoked) && result.failureCode != "" {
				out["receipt_state"], out["reply_recorded"], out["failure_code"] = result.State, false, result.failureCode
				return nil
			}
			return err
		}
		out["receipt_state"], out["reply_recorded"] = result.State, result.ReplyID != "" && result.Body != ""
		if result.failureCode != "" {
			out["failure_code"] = result.failureCode
		}
		if result.ReplyID != "" {
			out["reply_id"], out["answered_at"] = result.ReplyID, result.answeredAt
			text, _ := redactRouterReadContent(result.Body)
			excerpt := []rune(text)
			out["truncated"] = len(excerpt) > 2048
			out["untrusted_reply"] = string(excerpt[:min(2048, len(excerpt))])
		}
		return nil
	}
	request, ok := projectTaskEventRequestID(m)
	if !ok {
		return ErrProjectDialogResultInvalid
	}
	row, err := loadProjectInboxRow(ctx, tx, request)
	if err != nil || projectTaskEventBindingMatches(row, m, b) != nil {
		return ErrProjectInboxTargetMismatch
	}
	r := row.receipt
	if r.State == ProjectInboxProcessed && (r.TurnID != "dialog:"+id || r.ProcessEvidence != projectTaskEventEvidence(id) && r.ProcessEvidence != projectTaskEventSkippedEvidence(id)) {
		return errors.New("task event processing evidence mismatch")
	}
	out["request_id"], out["receipt_state"], out["processed_at"] = request, r.State, r.ProcessedAt
	out["internal_turn_only"], out["reply_recorded"], out["skipped"] = true, false, r.ProcessEvidence == projectTaskEventSkippedEvidence(id)
	return nil
}
