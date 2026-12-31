package mindfs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	projectref "mindfs/server/internal/controlsync/projectref"
)

// RecordProjectSessionReviewReply correlates one return from the reviewed
// session and wakes the project main dialog exactly once: the review row guards
// the transition and the inbox receipt deduplicates by the request number, so
// a replay neither posts a second message nor signals the dispatcher twice.
// The reply lands as an event-origin dialog message — sourced external material
// only, never a user instruction, an authorization, or an execution proof —
// and only within the request's own project root.
func (s *Service) RecordProjectSessionReviewReply(ctx context.Context, rootID string, in ProjectSessionReviewReply) (ProjectSessionReview, bool, error) {
	return s.recordProjectSessionReviewReply(ctx, rootID, in, nil)
}

func (s *Service) recordProjectSessionReviewReply(ctx context.Context, rootID string, in ProjectSessionReviewReply, verifiedRemote *ProjectSessionReviewDeliveryProof) (ProjectSessionReview, bool, error) {
	if s == nil {
		return ProjectSessionReview{}, false, errors.New("mindfs service not initialized")
	}
	for _, field := range []string{in.RequestID, in.AccountID, in.NodeID, in.SessionKey} {
		if strings.TrimSpace(field) == "" {
			return ProjectSessionReview{}, false, errors.New("project session review: incomplete reply identity")
		}
	}
	if strings.TrimSpace(in.Body) == "" || len(in.Body) > ProjectSessionReviewMaxBody {
		return ProjectSessionReview{}, false, errors.New("project session review: reply text missing or too large")
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return ProjectSessionReview{}, false, err
	}
	if err := projectSessionReviewSchema(ctx, store); err != nil {
		return ProjectSessionReview{}, false, err
	}
	row, err := scanProjectSessionReview(store.db.QueryRowContext(ctx,
		`SELECT `+projectSessionReviewCols+` FROM project_session_reviews WHERE request_id=?`, in.RequestID))
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectSessionReview{}, false, ErrProjectSessionReviewNotFound
	}
	if err != nil {
		return ProjectSessionReview{}, false, err
	}
	// Origin is verified against the recorded target before anything changes:
	// a reply from another session, account or node is rejected, not correlated.
	// A remote reply is recorded only in the originating project ledger.
	if strings.TrimSpace(rootID) != row.RootID {
		return ProjectSessionReview{}, false, ErrProjectSessionReviewOriginMismatch
	}
	if row.RemoteRoute != nil && verifiedRemote == nil {
		return ProjectSessionReview{}, false, ErrProjectSessionReviewOriginMismatch
	}
	if row.AccountID != in.AccountID || row.SessionKey != in.SessionKey ||
		(row.RemoteRoute == nil && row.NodeID != in.NodeID) ||
		(row.RemoteRoute != nil && row.RemoteRoute.TargetRef.NodeID != in.NodeID) {
		return ProjectSessionReview{}, false, ErrProjectSessionReviewOriginMismatch
	}
	if row.TaskID != in.TaskID {
		return ProjectSessionReview{}, false, ErrProjectSessionReviewOriginMismatch
	}
	if in.TaskID != "" {
		if row.RemoteRoute != nil && verifiedRemote != nil {
			// The remote delivery proof was checked by RecordRemote...; this
			// node has no authority to inspect the peer's task ledger.
		} else {
			// A worker token is not sufficient evidence by itself. The exact
			// receiving session must still be the running node session bound to
			// this task's current runflow; a completed, stopped, or rebound worker
			// cannot use a request left in its transcript.
			tasks, err := s.taskStore(rootID)
			if err != nil {
				return ProjectSessionReview{}, false, err
			}
			node, err := tasks.RunflowNodeBySessionKey(ctx, in.TaskID, in.SessionKey)
			if err != nil || node.Status != RunflowNodeRunning {
				return ProjectSessionReview{}, false, ErrProjectSessionReviewOriginMismatch
			}
			run, err := tasks.RunflowByID(ctx, node.RunID)
			if err != nil || run == nil || run.TaskID != in.TaskID {
				return ProjectSessionReview{}, false, ErrProjectSessionReviewOriginMismatch
			}
			task, err := tasks.GetTask(ctx, in.TaskID)
			if err != nil || task.Status != StatusRunning || task.ArchivedAt != "" {
				return ProjectSessionReview{}, false, ErrProjectSessionReviewOriginMismatch
			}
			bound, err := tasks.BoundRunflowID(ctx, in.TaskID)
			if err != nil || bound != node.RunID || node.RunID != row.WorkerRunID || node.ID != row.WorkerNodeID ||
				node.ExecutionGen != row.ExecutionGen || node.BindingVersion != row.BindingVersion {
				return ProjectSessionReview{}, false, ErrProjectSessionReviewOriginMismatch
			}
		}
	}
	hash := projectSessionReviewHash(in.Body)
	if row.RepliedAt != "" {
		if row.ReplyHash != hash {
			return ProjectSessionReview{}, false, fmt.Errorf("%w: conflicting reply for %s", ErrProjectSessionReviewConflict, in.RequestID)
		}
		if row.RemoteRoute == nil {
			return row, false, nil
		}
	}
	if row.DeliveryState == "" || row.DeliveryState == "dispatching" && verifiedRemote == nil {
		return ProjectSessionReview{}, false, ErrProjectSessionReviewNotDispatched
	}
	binding, ok, err := s.ResolveProjectContext(ctx, row.RootID, row.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		return ProjectSessionReview{}, false, fmt.Errorf("%w: project main context unavailable", ErrProjectInboxTargetMismatch)
	}
	if binding.Ref.NodeID != row.NodeID || binding.Ref.RootID != row.RootID ||
		binding.Ref.RootInstance != row.ProjectRootInstance || binding.Ref.Revision != row.ProjectRevision ||
		binding.OwnerID != row.ProjectOwnerID || binding.SessionKey != row.ProjectMainSessionKey {
		return ProjectSessionReview{}, false, ErrProjectInboxTargetMismatch
	}
	// The reply travels through the formal internal event channel: event
	// origin, its own source/timeline, an inbox receipt in the same
	// transaction, and one dispatcher wake per request number. It never becomes
	// current user input and never creates a user pending-answer record.
	msg, created, err := s.postProjectSessionReviewReplyEvent(ctx, binding, in, projectSessionReviewEnvelope(row, in.Body), row, verifiedRemote)
	if err != nil {
		return ProjectSessionReview{}, false, err
	}
	updated, err := s.GetProjectSessionReview(ctx, rootID, in.RequestID)
	if err != nil {
		return ProjectSessionReview{}, false, err
	}
	if updated.ReplyHash != hash || updated.ReplySession != in.SessionKey || updated.WakeMessageID != msg.ID {
		return ProjectSessionReview{}, false, ErrProjectSessionReviewConflict
	}
	return updated, created, nil
}

// ProjectSessionReviewRemoteRoute is immutable routing evidence shared by both
// nodes. OriginalMessageID is meaningful only together with MessageType.
type ProjectSessionReviewRemoteRoute struct {
	OriginRef               projectref.ProjectRef `json:"origin_ref"`
	TargetRef               projectref.ProjectRef `json:"target_ref"`
	OwnerID                 string                `json:"owner_id"`
	MainSessionKey          string                `json:"main_session_key"`
	MessageType             string                `json:"message_type"`
	OriginalDialogMessageID string                `json:"original_dialog_message_id"`
	InboxRequestID          string                `json:"inbox_request_id"`
}

// ProjectSessionReviewDeliveryProof is the JSON wire form of the remote node's
// durable row, obtained by authenticated source-check before accepting a reply.
type ProjectSessionReviewDeliveryProof struct {
	RequestID             string                           `json:"request_id"`
	AccountID             string                           `json:"account_id"`
	NodeID                string                           `json:"node_id"`
	RootID                string                           `json:"root_id"`
	ProjectID             string                           `json:"project_id"`
	SessionKey            string                           `json:"session_key"`
	ProjectRootInstance   string                           `json:"project_root_instance"`
	ProjectOwnerID        string                           `json:"project_owner_id"`
	ProjectMainSessionKey string                           `json:"project_main_session_key"`
	ProjectRevision       int64                            `json:"project_revision"`
	ExecutionGen          int64                            `json:"execution_gen"`
	BindingVersion        int64                            `json:"binding_version"`
	TaskID                string                           `json:"task_id"`
	WorkerRunID           string                           `json:"worker_run_id"`
	WorkerNodeID          string                           `json:"worker_node_id"`
	InputHash             string                           `json:"input_hash"`
	DeliveryState         string                           `json:"delivery_state"`
	DeliveredAt           string                           `json:"delivered_at"`
	RemoteRoute           *ProjectSessionReviewRemoteRoute `json:"remote_route"`
}

func ProjectSessionReviewDeliveryProofFromRow(row ProjectSessionReview) ProjectSessionReviewDeliveryProof {
	return ProjectSessionReviewDeliveryProof{RequestID: row.RequestID, AccountID: row.AccountID,
		NodeID: row.NodeID, RootID: row.RootID, ProjectID: row.ProjectID, SessionKey: row.SessionKey,
		ProjectRootInstance: row.ProjectRootInstance, ProjectRevision: row.ProjectRevision,
		ProjectOwnerID: row.ProjectOwnerID, ProjectMainSessionKey: row.ProjectMainSessionKey,
		TaskID: row.TaskID, WorkerRunID: row.WorkerRunID, WorkerNodeID: row.WorkerNodeID,
		ExecutionGen: row.ExecutionGen, BindingVersion: row.BindingVersion, InputHash: row.InputHash,
		DeliveryState: row.DeliveryState, DeliveredAt: row.DeliveredAt, RemoteRoute: row.RemoteRoute}
}

func projectSessionReviewRouteJSON(route *ProjectSessionReviewRemoteRoute) (string, error) {
	if route == nil {
		return "", nil
	}
	if !validReviewRef(route.OriginRef) || !validReviewRef(route.TargetRef) || route.OriginRef.NodeID == route.TargetRef.NodeID ||
		route.OriginRef.ProjectID != route.TargetRef.ProjectID ||
		strings.TrimSpace(route.OwnerID) == "" || strings.TrimSpace(route.MainSessionKey) == "" ||
		strings.TrimSpace(route.MessageType) == "" || strings.TrimSpace(route.OriginalDialogMessageID) == "" ||
		strings.TrimSpace(route.InboxRequestID) == "" {
		return "", errors.New("project session review: incomplete remote route")
	}
	data, err := json.Marshal(route)
	return string(data), err
}

type ProjectSessionReviewOriginMessageIdentity struct {
	MessageType     string
	DialogMessageID string
	InboxRequestID  string
}

// ProjectSessionReviewOriginMessage resolves the exact stored message and its
// receipt identity; callers must not infer a receipt number from a dialog ID.
func (s *Service) ResolveProjectSessionReviewOriginMessage(ctx context.Context, rootID, messageID string) (ProjectSessionReviewOriginMessageIdentity, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return ProjectSessionReviewOriginMessageIdentity{}, err
	}
	if err := ensureProjectDialogSchema(ctx, store.db); err != nil {
		return ProjectSessionReviewOriginMessageIdentity{}, err
	}
	msg, err := scanProjectDialogMessage(store.db.QueryRowContext(ctx, projectDialogSelect+` WHERE root_id=? AND id=?`, rootID, messageID))
	if err != nil {
		return ProjectSessionReviewOriginMessageIdentity{}, ErrProjectDialogMessageNotFound
	}
	if msg.ContextKey != ProjectMainContextKey {
		return ProjectSessionReviewOriginMessageIdentity{}, ErrProjectDialogMessageMismatch
	}
	main, found, err := s.ResolveProjectContext(ctx, rootID, msg.ProjectID, ProjectMainContextKey)
	if err != nil || !found || msg.OwnerID != main.OwnerID {
		return ProjectSessionReviewOriginMessageIdentity{}, ErrProjectInboxTargetMismatch
	}
	out := ProjectSessionReviewOriginMessageIdentity{DialogMessageID: msg.ID}
	out.MessageType, out.InboxRequestID, err = projectSessionReviewOriginIdentity(msg)
	if err != nil {
		return ProjectSessionReviewOriginMessageIdentity{}, ErrProjectDialogMessageMismatch
	}
	receipt, err := store.ProjectInbox().GetReceipt(ctx, out.InboxRequestID)
	if err != nil || receipt.RootID != msg.RootID || receipt.ProjectID != msg.ProjectID ||
		receipt.SessionKey != main.SessionKey || receipt.TaskID != "" || receipt.State == ProjectInboxRevoked ||
		receipt.BindingVersion != main.Revision {
		return ProjectSessionReviewOriginMessageIdentity{}, ErrProjectInboxTargetMismatch
	}
	return out, nil
}

func validReviewRef(ref projectref.ProjectRef) bool {
	return strings.TrimSpace(ref.ProjectID) != "" && strings.TrimSpace(ref.NodeID) != "" &&
		strings.TrimSpace(ref.RootID) != "" && strings.TrimSpace(ref.RootInstance) != "" && ref.Revision > 0
}

// CheckProjectReviewOrigin is also called by the single-use delivery receipt
// callback. No network operations run under the read transaction.
func (s *Service) CheckProjectReviewOrigin(ctx context.Context, route *ProjectSessionReviewRemoteRoute, requestID string) error {
	if route == nil || requestID == "" {
		return ErrProjectSessionReviewOriginMismatch
	}
	ref := route.OriginRef
	store, err := s.taskStore(ref.RootID)
	if err != nil {
		return err
	}
	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	binding, ok, err := lookupProjectContext(ctx, tx, ref.RootID, ref.ProjectID, ProjectMainContextKey)
	if err != nil || !ok {
		return ErrProjectSessionReviewOriginMismatch
	}
	return verifyRemoteReviewOriginTx(ctx, tx, binding, ProjectSessionReview{RemoteRoute: route, RequestID: requestID})
}

func verifyRemoteReviewOriginTx(ctx context.Context, tx *sql.Tx, binding ProjectContext, row ProjectSessionReview) error {
	route := row.RemoteRoute
	if route == nil || route.OriginRef != binding.Ref || route.OwnerID != binding.OwnerID ||
		route.MainSessionKey != binding.SessionKey {
		return ErrProjectSessionReviewOriginMismatch
	}
	var allowed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_owners
 WHERE project_id=? AND owner_id=? AND node_id=? AND root_id=? AND root_instance=? AND revision=?)
 AND NOT EXISTS(SELECT 1 FROM project_stops WHERE project_id=? AND root_id=? AND node_id=? AND state='confirmed' AND action_id IN ('',?,?,?))`,
		binding.ProjectID, binding.OwnerID, binding.NodeID, binding.RootID, binding.RootInstance, binding.Revision,
		binding.ProjectID, binding.RootID, binding.NodeID, row.RequestID, route.OriginalDialogMessageID, route.InboxRequestID).Scan(&allowed); err != nil || !allowed {
		return ErrProjectSessionReviewOriginMismatch
	}
	msg, err := scanProjectDialogMessage(tx.QueryRowContext(ctx,
		projectDialogSelect+` WHERE root_id=? AND id=?`, binding.RootID, route.OriginalDialogMessageID))
	if err != nil || msg.ProjectID != binding.ProjectID || msg.ContextKey != ProjectMainContextKey {
		return ErrProjectSessionReviewOriginMismatch
	}
	actualType, actualReceipt, err := projectSessionReviewOriginIdentity(msg)
	if err != nil {
		return ErrProjectSessionReviewOriginMismatch
	}
	if actualType != route.MessageType || actualReceipt != route.InboxRequestID {
		return ErrProjectSessionReviewOriginMismatch
	}
	receipt, err := loadProjectInboxRow(ctx, tx, route.InboxRequestID)
	if err != nil || receipt.receipt.RootID != binding.RootID || receipt.receipt.ProjectID != binding.ProjectID ||
		receipt.receipt.SessionKey != binding.SessionKey || receipt.receipt.TaskID != "" ||
		receipt.receipt.State == ProjectInboxRevoked || receipt.receipt.BindingVersion != binding.Revision ||
		receipt.body != msg.Body || msg.OwnerID != binding.OwnerID {
		return ErrProjectSessionReviewOriginMismatch
	}
	return nil
}

func projectSessionReviewOriginIdentity(msg ProjectDialogMessage) (string, string, error) {
	switch {
	case msg.Origin == ProjectDialogOriginUser:
		return "user", projectDialogInboxRequestID(msg.ID), nil
	case func() bool { _, ok := projectTaskEventRequestID(msg); return ok }():
		requestID, _ := projectTaskEventRequestID(msg)
		return "task-event", requestID, nil
	case func() bool { _, ok := projectSessionReviewEventRequestID(msg); return ok }():
		requestID, _ := projectSessionReviewEventRequestID(msg)
		return "project-session-review", requestID, nil
	default:
		return "", "", ErrProjectDialogMessageMismatch
	}
}

// GetProjectSessionReview returns the immutable request row for route checks.
func (s *Service) GetProjectSessionReview(ctx context.Context, rootID, requestID string) (ProjectSessionReview, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return ProjectSessionReview{}, err
	}
	if err := projectSessionReviewSchema(ctx, store); err != nil {
		return ProjectSessionReview{}, err
	}
	row, err := scanProjectSessionReview(store.db.QueryRowContext(ctx,
		`SELECT `+projectSessionReviewCols+` FROM project_session_reviews WHERE request_id=?`, requestID))
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectSessionReview{}, ErrProjectSessionReviewNotFound
	}
	if err == nil && row.RootID != rootID {
		return ProjectSessionReview{}, ErrProjectSessionReviewOriginMismatch
	}
	return row, err
}

// RecordRemoteProjectSessionReviewReply permits an early reply only when the
// caller supplies the exact persisted delivery row read back from the peer.
func (s *Service) RecordRemoteProjectSessionReviewReply(ctx context.Context, rootID string,
	in ProjectSessionReviewReply, verifiedDelivery ProjectSessionReviewDeliveryProof) (ProjectSessionReview, bool, error) {
	row, err := s.GetProjectSessionReview(ctx, rootID, in.RequestID)
	if err != nil {
		return ProjectSessionReview{}, false, err
	}
	if row.RemoteRoute == nil || verifiedDelivery.RemoteRoute == nil ||
		!ReviewDeliveryMatches(row, verifiedDelivery) ||
		(verifiedDelivery.DeliveryState != "submitted" && verifiedDelivery.DeliveryState != "delivered") {
		return ProjectSessionReview{}, false, ErrProjectSessionReviewOriginMismatch
	}
	return s.recordProjectSessionReviewReply(ctx, rootID, in, &verifiedDelivery)
}

// ReviewDeliveryMatches binds a peer receipt to the original request and Worker.
func ReviewDeliveryMatches(row ProjectSessionReview, p ProjectSessionReviewDeliveryProof) bool {
	return row.RemoteRoute != nil && p.RemoteRoute != nil && *row.RemoteRoute == *p.RemoteRoute &&
		p.RequestID == row.RequestID && p.AccountID == row.AccountID && p.NodeID == p.RemoteRoute.TargetRef.NodeID &&
		p.RootID == p.RemoteRoute.TargetRef.RootID && p.ProjectID == row.ProjectID && p.ProjectID == p.RemoteRoute.TargetRef.ProjectID &&
		p.ProjectRootInstance == p.RemoteRoute.TargetRef.RootInstance && p.ProjectRevision == p.RemoteRoute.TargetRef.Revision &&
		p.SessionKey == row.SessionKey && p.TaskID == row.TaskID && p.WorkerRunID == row.WorkerRunID && p.WorkerNodeID == row.WorkerNodeID &&
		p.ExecutionGen == row.ExecutionGen && p.BindingVersion == row.BindingVersion && p.InputHash == row.InputHash
}

func nullableReviewRoute(routeJSON string) any {
	if routeJSON == "" {
		return nil
	}
	return routeJSON
}

func sameReviewRouteJSON(route *ProjectSessionReviewRemoteRoute, expected string) bool {
	got, err := projectSessionReviewRouteJSON(route)
	return err == nil && got == expected
}

func remoteReviewRouteMatchesRequest(route *ProjectSessionReviewRemoteRoute, req ProjectSessionReviewRequest) bool {
	if route == nil {
		return true
	}
	_, err := projectSessionReviewRouteJSON(route)
	if err != nil || route.TargetRef.ProjectID != req.ProjectID {
		return false
	}
	local := projectref.ProjectRef{ProjectID: req.ProjectID, NodeID: req.NodeID, RootID: req.RootID,
		RootInstance: req.ProjectRootInstance, Revision: req.ProjectRevision}
	return local == route.OriginRef || local == route.TargetRef
}
