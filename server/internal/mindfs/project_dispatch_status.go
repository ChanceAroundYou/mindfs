package mindfs

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"
)

const (
	dialogRejectedTools       = "project_rejected_tools"
	dialogRejectedPreparation = "project_rejected_preparation"
	dialogRejectedSend        = "project_rejected_send"
	dialogEmptyReply          = "project_empty_reply"
)

func dialogFailureCode(reason string) string {
	switch reason {
	case dialogRejectedTools:
		return "tool_binding"
	case dialogRejectedPreparation:
		return "prepare_failed"
	case dialogRejectedSend:
		return "send_rejected"
	case dialogEmptyReply:
		return "empty_reply"
	}
	return ""
}

// Only the admission boundary can attest that the SDK was never called.
// Timeouts, a missing usage report or an empty tool list cannot prove this.
type projectSendRejection struct {
	cause  error
	reason string
}

func (e *projectSendRejection) Error() string { return e.cause.Error() }
func (e *projectSendRejection) Unwrap() error { return e.cause }

func ProjectSendRejected(err error, toolBinding bool) error {
	if err == nil {
		return nil
	}
	reason := dialogRejectedSend
	if toolBinding {
		reason = dialogRejectedTools
	}
	return &projectSendRejection{err, reason}
}

func (rs *RouterService) rejectDialogBeforeSend(ctx context.Context, c ProjectContext, msg *ProjectDialogMessage, reason string, cause error) error {
	if msg == nil || !workspaceTaskRequest(*msg) || c.ContextKey != ProjectMainContextKey || c.TaskID != "" || dialogFailureCode(reason) == "" {
		return cause
	}
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	changed, err := rs.service.closeDialogInput(finish, rs.taskStore().ProjectInbox(), c, msg.ID, reason)
	if err != nil {
		return errors.Join(cause, err)
	}
	if changed {
		log.Printf("[router] project dialog not sent root=%s project=%s message=%s code=%s", c.RootID, c.ProjectID, msg.ID, dialogFailureCode(reason))
	}
	return cause
}

// An outstanding stop target is not evidence of a live model call. Only
// attribute progress to an active matching turn in this exact binding.
func (s *Service) workspaceReplyPhase(c ProjectContext) (string, string) {
	t := s.workspaceTurn(c)
	if t == nil {
		return "", ""
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	select {
	case <-t.done:
		return "", ""
	default:
	}
	phase := t.reply.activity()
	if phase == "" {
		phase = "preparing"
		if t.reply.sendStarted {
			phase = "waiting"
		}
	}
	return t.TurnID, phase
}

func (m *WorkspaceExchange) setDispatchPhase(out ProjectDialogResult, active, phase string) {
	switch m.State {
	case "received":
		m.Phase = "queued"
	case "consumed":
		m.Phase = "unknown"
		if !out.consumedAt.IsZero() {
			m.StartedAt = formatProjectTime(out.consumedAt)
		}
		if active == projectDialogInboxRequestID(m.ID) {
			m.Phase = phase
		}
	}
}

// Legacy turns had no durable send boundary. Only return a diagnostic hint
// for the exact failed turn. This never authorizes a retry or changes state.
func previousAdmissionHint(ctx context.Context, tx *sql.Tx, c ProjectContext, id string) string {
	var rejected bool
	err := tx.QueryRowContext(ctx, `SELECT last_error IN (?,?) FROM project_context_sessions
 WHERE project_id=? AND context_key=? AND root_id=? AND project_owner_id=? AND session_key=? AND turn_id=? AND status=?`,
		ErrRouterReadCapabilityUnverified.Error()+`: tool "project_session_review_status" outside project whitelist`,
		ErrRouterReadCapabilityUnverified.Error()+`: tool "project_session_review" outside project whitelist`,
		c.ProjectID, c.ContextKey, c.RootID, c.OwnerID, c.SessionKey, projectDialogInboxRequestID(id), RouterSessionFailed).Scan(&rejected)
	if err == nil && rejected {
		return "tool_binding"
	}
	return ""
}
