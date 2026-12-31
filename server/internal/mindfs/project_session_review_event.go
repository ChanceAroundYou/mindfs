package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project session review replies reach the project main dialog through the
// formal internal event channel, never through user input: the message is an
// event-origin dialog message with its own source/timeline and an inbox
// receipt in the same transaction, so the dispatcher wakes the lane exactly
// once per request number. The turn prompt keeps RawInput empty (event kind),
// the reply is carried as sourced background material, no user pending-answer
// record is created, and a real user's pending questions are untouched.
const (
	projectSessionReviewEventKind          = "project_session_review_reply"
	projectSessionReviewEventClientPrefix  = "psr-event:"
	projectSessionReviewEventPayloadPrefix = `{"kind":"project_session_review_reply"`
)

type projectSessionReviewEventPayload struct {
	Kind         string `json:"kind"`
	RootID       string `json:"root_id"`
	ProjectID    string `json:"project_id"`
	ContextKey   string `json:"context_key"`
	OwnerID      string `json:"owner_id"`
	NodeID       string `json:"node_id"`
	RootInstance string `json:"root_instance"`
	Revision     int64  `json:"revision"`
	SessionKey   string `json:"session_key"`
	RequestID    string `json:"request_id"`
	ReplySession string `json:"reply_session"`
	ReplyHash    string `json:"reply_hash"`
}

func projectSessionReviewEventClientMessageID(requestID string) string {
	return projectSessionReviewEventClientPrefix + requestID
}

// projectSessionReviewEventRequestID extracts the original request number of
// an explicit internal review event. Only the internal origin, source,
// timeline and client-number prefix together count; a plain POST event or an
// older message never matches.
func projectSessionReviewEventRequestID(msg ProjectDialogMessage) (string, bool) {
	if msg.Origin != ProjectDialogOriginEvent || msg.Source != projectSessionReviewSource ||
		msg.Timeline != projectSessionReviewTimeline ||
		!strings.HasPrefix(msg.ClientMessageID, projectSessionReviewEventClientPrefix) {
		return "", false
	}
	requestID := strings.TrimPrefix(msg.ClientMessageID, projectSessionReviewEventClientPrefix)
	if requestID == "" || strings.TrimSpace(requestID) != requestID {
		return "", false
	}
	return requestID, true
}

func routeReviewOriginID(row ProjectSessionReview) string {
	if row.RemoteRoute == nil {
		return ""
	}
	return row.RemoteRoute.OriginalDialogMessageID
}

func routeReviewInboxID(row ProjectSessionReview) string {
	if row.RemoteRoute == nil {
		return ""
	}
	return row.RemoteRoute.InboxRequestID
}

func buildProjectSessionReviewEventPayload(binding ProjectContext, requestID, replySession, replyBody string) (string, error) {
	payload := projectSessionReviewEventPayload{
		Kind: projectSessionReviewEventKind, RootID: binding.RootID, ProjectID: binding.ProjectID,
		ContextKey: binding.ContextKey, OwnerID: binding.OwnerID, NodeID: binding.NodeID,
		RootInstance: binding.RootInstance, Revision: binding.Revision,
		SessionKey: binding.SessionKey, RequestID: requestID,
		ReplySession: replySession, ReplyHash: projectSessionReviewHash(replyBody),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("project dialog: marshal review event payload: %w", err)
	}
	if !strings.HasPrefix(string(raw), projectSessionReviewEventPayloadPrefix) {
		return "", errors.New("project dialog: review event payload prefix drift")
	}
	return string(raw), nil
}

func parseProjectSessionReviewEventPayload(raw string) (projectSessionReviewEventPayload, error) {
	if !strings.HasPrefix(raw, projectSessionReviewEventPayloadPrefix) {
		return projectSessionReviewEventPayload{}, fmt.Errorf("%w: not a review event payload", ErrProjectInboxTargetMismatch)
	}
	var payload projectSessionReviewEventPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return projectSessionReviewEventPayload{}, fmt.Errorf("%w: decode review event payload: %v", ErrProjectInboxInvalid, err)
	}
	if payload.Kind != projectSessionReviewEventKind || payload.RootID == "" || payload.ProjectID == "" ||
		payload.ContextKey != ProjectMainContextKey || payload.OwnerID == "" || payload.NodeID == "" ||
		payload.RootInstance == "" || payload.Revision < 1 || payload.SessionKey == "" ||
		payload.SessionKey != RouterSessionKeyForProjectContext(payload.ProjectID, payload.ContextKey) ||
		payload.RequestID == "" || payload.ReplySession == "" || payload.ReplyHash == "" {
		return projectSessionReviewEventPayload{}, fmt.Errorf("%w: incomplete review event payload", ErrProjectInboxTargetMismatch)
	}
	return payload, nil
}

func projectSessionReviewEventReceiptMatches(row projectInboxRow, msg ProjectDialogMessage) error {
	requestID, ok := projectSessionReviewEventRequestID(msg)
	if !ok {
		return fmt.Errorf("%w: message is not an explicit internal review event", ErrProjectInboxTargetMismatch)
	}
	r := row.receipt
	if r.RequestID != requestID || r.RootID != msg.RootID || r.ProjectID != msg.ProjectID ||
		r.TaskID != "" || r.SessionKey == "" || row.body != msg.Body {
		return fmt.Errorf("%w: review event receipt %s does not match message %s",
			ErrProjectInboxTargetMismatch, requestID, msg.ID)
	}
	payload, err := parseProjectSessionReviewEventPayload(row.payloadJSON)
	if err != nil {
		return err
	}
	if payload.RootID != msg.RootID || payload.ProjectID != msg.ProjectID ||
		payload.ContextKey != msg.ContextKey || payload.OwnerID != msg.OwnerID ||
		payload.SessionKey != r.SessionKey || payload.Revision != r.BindingVersion ||
		payload.RequestID != requestID {
		return fmt.Errorf("%w: review event receipt %s payload target differs from message %s",
			ErrProjectInboxTargetMismatch, requestID, msg.ID)
	}
	return nil
}

// PostProjectSessionReviewReplyEvent is service-internal: it validates the
// full project main binding, lands the review reply as an event-origin dialog
// message and its received receipt in one transaction, and wakes the dialog
// dispatcher once. Re-posting the same request number replays the stored
// message without a second wake; a different body under the same number is a
// conflict. No user pending-answer record is created.
func (s *Service) PostProjectSessionReviewReplyEvent(ctx context.Context, binding ProjectContext, in ProjectSessionReviewReply, body string, expected ProjectSessionReview) (ProjectDialogMessage, bool, error) {
	return s.postProjectSessionReviewReplyEvent(ctx, binding, in, body, expected, nil)
}

func (s *Service) postProjectSessionReviewReplyEvent(ctx context.Context, binding ProjectContext, in ProjectSessionReviewReply, body string,
	expected ProjectSessionReview, verifiedRemote *ProjectSessionReviewDeliveryProof) (ProjectDialogMessage, bool, error) {
	if s == nil {
		return ProjectDialogMessage{}, false, errors.New("mindfs service not initialized")
	}
	if err := validateProjectTaskEventBinding(binding, binding.RootID); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	store, err := s.taskStore(binding.RootID)
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if err := ensureProjectDialogSchema(ctx, store.db); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if err := ensureProjectContextSchema(ctx, store.db); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if err := projectSessionReviewSchema(ctx, store); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	inbox := store.ProjectInbox()
	if err := inbox.ensureSchema(); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	payloadJSON, err := buildProjectSessionReviewEventPayload(binding, in.RequestID, in.SessionKey, in.Body)
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	clientMessageID := projectSessionReviewEventClientMessageID(in.RequestID)

	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	defer tx.Rollback()
	current, ok, err := lookupProjectContext(ctx, tx, binding.RootID, binding.ProjectID, binding.ContextKey)
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if !ok || current != binding {
		return ProjectDialogMessage{}, false, ErrProjectInboxTargetMismatch
	}
	row, err := scanProjectSessionReview(tx.QueryRowContext(ctx,
		`SELECT `+projectSessionReviewCols+` FROM project_session_reviews WHERE request_id=?`, in.RequestID))
	if err != nil || !sameProjectSessionReviewOrigin(row, expected, in) || row.DeliveryState == "" ||
		row.ProjectRootInstance != binding.RootInstance || row.ProjectRevision != binding.Revision ||
		row.ProjectOwnerID != binding.OwnerID || row.ProjectMainSessionKey != binding.SessionKey {
		return ProjectDialogMessage{}, false, ErrProjectSessionReviewOriginMismatch
	}
	if row.RemoteRoute != nil {
		if verifiedRemote == nil || !ReviewDeliveryMatches(row, *verifiedRemote) ||
			(verifiedRemote.DeliveryState != "submitted" && verifiedRemote.DeliveryState != "delivered") ||
			(row.DeliveryState != "dispatching" && row.DeliveryState != "unknown" && row.DeliveryState != verifiedRemote.DeliveryState) {
			return ProjectDialogMessage{}, false, ErrProjectSessionReviewOriginMismatch
		}
		if err := verifyRemoteReviewOriginTx(ctx, tx, binding, row); err != nil {
			return ProjectDialogMessage{}, false, err
		}
	} else if verifiedRemote != nil {
		return ProjectDialogMessage{}, false, ErrProjectSessionReviewOriginMismatch
	}
	// A dropped ACK leaves local delivery unknown. Only the authenticated
	// peer receipt can resolve it while recording this reply.
	if row.DeliveryState == "dispatching" || (row.RemoteRoute != nil && row.DeliveryState == "unknown") {
		if verifiedRemote == nil {
			return ProjectDialogMessage{}, false, ErrProjectSessionReviewOriginMismatch
		}
		result, err := tx.ExecContext(ctx, `UPDATE project_session_reviews SET delivery_state=?, delivered_at=?, last_error='', updated_at=?
 WHERE request_id=? AND delivery_state IN ('dispatching','unknown') AND replied_at=''`, verifiedRemote.DeliveryState,
			verifiedRemote.DeliveredAt, formatProjectTime(time.Now().UTC()), in.RequestID)
		if err != nil {
			return ProjectDialogMessage{}, false, err
		}
		if changed, err := result.RowsAffected(); err != nil || changed != 1 {
			if err != nil {
				return ProjectDialogMessage{}, false, err
			}
			return ProjectDialogMessage{}, false, ErrProjectSessionReviewOriginMismatch
		}
		row.DeliveryState = verifiedRemote.DeliveryState
		row.DeliveredAt = verifiedRemote.DeliveredAt
	}
	var stopped bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM project_stops
 WHERE project_id=? AND root_id=? AND node_id=? AND state='confirmed' AND action_id IN ('',?,?,?))`,
		row.ProjectID, row.RootID, row.NodeID, row.RequestID, routeReviewOriginID(row), routeReviewInboxID(row)).Scan(&stopped); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if stopped || row.RemoteRoute == nil && row.TaskID != "" && !projectReviewWorkerCurrentTx(ctx, tx, row) {
		return ProjectDialogMessage{}, false, ErrProjectSessionReviewOriginMismatch
	}
	// Replayed remote replies must still point to the committed event.
	// Never recreate a missing event or receipt after a lost acknowledgement.
	if row.RemoteRoute != nil && (row.RepliedAt != "" || expected.RepliedAt != "") {
		if row.RepliedAt == "" || row.ReplySession != in.SessionKey || row.ReplyHash != projectSessionReviewHash(in.Body) {
			return ProjectDialogMessage{}, false, ErrProjectSessionReviewConflict
		}
		stored, err := loadProjectSessionReviewEventReplayMessage(ctx, tx, binding, clientMessageID, in.RequestID, body, payloadJSON)
		if err != nil || stored.ID != row.WakeMessageID {
			return ProjectDialogMessage{}, false, ErrProjectSessionReviewConflict
		}
		return stored, false, nil
	}
	_, created, err := inbox.WithTx(tx).Receive(ctx, ProjectInboxRequest{
		RequestID: in.RequestID,
		Scope: ProjectInboxScope{
			RootID: binding.RootID, ProjectID: binding.ProjectID,
			SessionKey: binding.SessionKey, TaskID: "",
		},
		Body: body, PayloadJSON: payloadJSON, BindingVersion: binding.Revision,
	})
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if !created {
		msg, loadErr := loadProjectSessionReviewEventReplayMessage(ctx, tx, binding, clientMessageID, in.RequestID, body, payloadJSON)
		if loadErr != nil {
			return ProjectDialogMessage{}, false, loadErr
		}
		if err := markProjectSessionReviewReplyTx(ctx, tx, in, msg.ID); err != nil {
			return ProjectDialogMessage{}, false, err
		}
		if err := tx.Commit(); err != nil {
			return ProjectDialogMessage{}, false, err
		}
		return msg, false, nil
	}
	existing, err := findExistingProjectDialogMessage(ctx, tx, binding.RootID,
		binding.ProjectID, binding.ContextKey, clientMessageID, "")
	if err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if existing != nil {
		return ProjectDialogMessage{}, false, fmt.Errorf(
			"%w: review event client message id %q already exists", ErrProjectInboxConflict, clientMessageID)
	}
	msgID := newID("pmsg")
	replyID := "dialog:" + msgID
	var seq int64
	if err := tx.QueryRowContext(ctx, `
SELECT COALESCE(MAX(seq), 0) + 1 FROM project_dialog_messages
WHERE root_id = ? AND project_id = ? AND context_key = ?`,
		binding.RootID, binding.ProjectID, binding.ContextKey).Scan(&seq); err != nil {
		return ProjectDialogMessage{}, false, fmt.Errorf("project dialog: next seq: %w", err)
	}
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_dialog_messages (
  id, root_id, project_id, context_key, owner_id, seq, reply_id, reply_to_id,
  client_message_id, body, origin, source, timeline, attachments_json, state, created_at
) VALUES (?,?,?,?,?,?,?,'',?,?,?,?,?,'[]','recorded',?)`,
		msgID, binding.RootID, binding.ProjectID, binding.ContextKey, binding.OwnerID, seq,
		replyID, clientMessageID, body, ProjectDialogOriginEvent,
		projectSessionReviewSource, projectSessionReviewTimeline, formatProjectTime(now)); err != nil {
		return ProjectDialogMessage{}, false, fmt.Errorf("project dialog: insert review event: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO project_dialog_context_state (
  root_id, project_id, context_key, business_opened, technical_generation, updated_at
) VALUES (?, ?, ?, 0, 0, ?)
ON CONFLICT(root_id, project_id, context_key) DO NOTHING`,
		binding.RootID, binding.ProjectID, binding.ContextKey, formatProjectTime(now)); err != nil {
		return ProjectDialogMessage{}, false, fmt.Errorf("project dialog: review event state: %w", err)
	}
	if err := markProjectSessionReviewReplyTx(ctx, tx, in, msgID); err != nil {
		return ProjectDialogMessage{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return ProjectDialogMessage{}, false, fmt.Errorf("project dialog: commit review event: %w", err)
	}
	msg := ProjectDialogMessage{
		ID: msgID, RootID: binding.RootID, ProjectID: binding.ProjectID,
		ContextKey: binding.ContextKey, OwnerID: binding.OwnerID, Sequence: seq,
		ReplyID: replyID, ClientMessageID: clientMessageID, Body: body,
		Origin: ProjectDialogOriginEvent, Source: projectSessionReviewSource,
		Timeline: projectSessionReviewTimeline, Attachments: []ProjectDialogAttachment{},
		State: "recorded", CreatedAt: now,
	}
	s.notifyProjectDialog(msg.RootID, msg.ProjectID, msg.ContextKey)
	return msg, true, nil
}

func markProjectSessionReviewReplyTx(ctx context.Context, tx *sql.Tx, in ProjectSessionReviewReply, messageID string) error {
	now := formatProjectTime(time.Now().UTC())
	res, err := tx.ExecContext(ctx, `UPDATE project_session_reviews
 SET replied_at=?, reply_hash=?, reply_session=?, wake_message_id=?, updated_at=?
 WHERE request_id=? AND replied_at='' AND delivery_state IN ('submitted','delivered','unknown')`,
		now, projectSessionReviewHash(in.Body), in.SessionKey, messageID, now, in.RequestID)
	if err != nil {
		return fmt.Errorf("project session review: record reply: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 1 {
		return nil
	}
	var repliedAt, replyHash, replySession, wakeID string
	err = tx.QueryRowContext(ctx, `SELECT replied_at,reply_hash,reply_session,wake_message_id
 FROM project_session_reviews WHERE request_id=?`, in.RequestID).Scan(&repliedAt, &replyHash, &replySession, &wakeID)
	if err != nil {
		return err
	}
	if repliedAt != "" && replyHash == projectSessionReviewHash(in.Body) && replySession == in.SessionKey && wakeID == messageID {
		return nil
	}
	return ErrProjectSessionReviewNotDispatched
}

func loadProjectSessionReviewEventReplayMessage(ctx context.Context, tx *sql.Tx, binding ProjectContext,
	clientMessageID, requestID, body, payload string) (ProjectDialogMessage, error) {
	msg, err := scanProjectDialogMessage(tx.QueryRowContext(ctx, projectDialogSelect+`
 WHERE root_id = ? AND project_id = ? AND context_key = ? AND client_message_id = ?`,
		binding.RootID, binding.ProjectID, binding.ContextKey, clientMessageID))
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectDialogMessage{}, fmt.Errorf(
			"project dialog: review event receipt %s has no stored message", requestID)
	}
	if err != nil {
		return ProjectDialogMessage{}, fmt.Errorf("project dialog: load review event replay: %w", err)
	}
	if msg.RootID != binding.RootID || msg.ProjectID != binding.ProjectID ||
		msg.ContextKey != binding.ContextKey || msg.OwnerID != binding.OwnerID ||
		msg.Origin != ProjectDialogOriginEvent || msg.Source != projectSessionReviewSource ||
		msg.Timeline != projectSessionReviewTimeline || msg.ClientMessageID != clientMessageID ||
		msg.Body != body {
		return ProjectDialogMessage{}, fmt.Errorf("%w: review event replay message %s differs from request",
			ErrProjectInboxConflict, msg.ID)
	}
	row, err := loadProjectInboxRow(ctx, tx, requestID)
	if err != nil {
		return ProjectDialogMessage{}, err
	}
	if err := projectSessionReviewEventReceiptMatches(row, msg); err != nil {
		return ProjectDialogMessage{}, err
	}
	if row.payloadJSON != payload || row.receipt.State == ProjectInboxRevoked || row.receipt.RootID != binding.RootID || row.receipt.ProjectID != binding.ProjectID ||
		row.receipt.SessionKey != binding.SessionKey || row.receipt.TaskID != "" ||
		row.receipt.BindingVersion != binding.Revision {
		return ProjectDialogMessage{}, fmt.Errorf("%w: review event replay target differs from binding",
			ErrProjectInboxTargetMismatch)
	}
	return msg, nil
}

func (s *Service) verifyProjectSessionReviewEventReceipt(ctx context.Context, msg ProjectDialogMessage, requestID string) error {
	store, err := s.taskStore(msg.RootID)
	if err != nil {
		return err
	}
	row, err := loadProjectInboxRow(ctx, store.db, requestID)
	if err != nil {
		return fmt.Errorf("project dialog: load review event receipt: %w", err)
	}
	return projectSessionReviewEventReceiptMatches(row, msg)
}

// confirmProjectSessionReviewProcessed runs only after the dispatcher got a
// real turn result: it re-verifies the authoritative binding, turn identity
// and receipt target inside one transaction, then marks the original request
// number processed. The same request number is never dispatched twice.
func confirmProjectSessionReviewProcessed(ctx context.Context, store *TaskStore, binding ProjectContext,
	msg ProjectDialogMessage, out ProjectContextRunResult) error {
	return retryDialogReceipt(ctx, func() error { return confirmProjectSessionReviewProcessedOnce(ctx, store, binding, msg, out) })
}

func confirmProjectSessionReviewProcessedOnce(ctx context.Context, store *TaskStore, binding ProjectContext,
	msg ProjectDialogMessage, out ProjectContextRunResult) error {
	requestID, ok := projectSessionReviewEventRequestID(msg)
	if !ok {
		return fmt.Errorf("%w: message is not an explicit internal review event", ErrProjectInboxTargetMismatch)
	}
	if err := validateProjectTaskEventTurn(binding, msg, out); err != nil {
		return err
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, found, err := lookupProjectContext(ctx, tx, binding.RootID, binding.ProjectID, binding.ContextKey)
	if err != nil {
		return err
	}
	if !found || current != binding {
		return ErrProjectInboxTargetMismatch
	}
	row, err := loadProjectInboxRow(ctx, tx, requestID)
	if err != nil {
		return err
	}
	if err := projectSessionReviewEventReceiptMatches(row, msg); err != nil {
		return err
	}
	r := row.receipt
	if r.RootID != binding.RootID || r.ProjectID != binding.ProjectID ||
		r.SessionKey != binding.SessionKey || r.TaskID != "" ||
		r.BindingVersion != binding.Revision {
		return fmt.Errorf("%w: review event receipt %s target differs from binding",
			ErrProjectInboxTargetMismatch, requestID)
	}
	turnID := out.Turn.TurnID
	evidence := "event:" + msg.ID
	switch r.State {
	case ProjectInboxRevoked:
		return fmt.Errorf("%w: %s", ErrProjectInboxRevoked, requestID)
	case ProjectInboxProcessed:
		if r.TurnID == turnID && r.ProcessEvidence == evidence {
			return nil
		}
		return fmt.Errorf("project dialog: review event %s processed with unexpected turn/evidence", msg.ID)
	case ProjectInboxConsumed:
	case ProjectInboxReceived:
		return fmt.Errorf("%w: %s", ErrProjectInboxNotConsumed, requestID)
	default:
		return fmt.Errorf("%w: unknown inbox state %q", ErrProjectInboxInvalid, r.State)
	}
	if r.TurnID != turnID {
		return fmt.Errorf("%w: review event receipt turn %q differs from turn %q",
			ErrProjectInboxTargetMismatch, requestID, turnID)
	}
	if _, _, err := store.ProjectInbox().WithTx(tx).ConfirmProcessed(ctx,
		ProjectInboxProcessRequest{RequestID: requestID, Evidence: evidence}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("project dialog: commit review event processed: %w", err)
	}
	return nil
}
