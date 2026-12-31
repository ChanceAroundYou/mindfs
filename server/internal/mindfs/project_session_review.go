package mindfs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Project session review binds one review request from the project main dialog
// to one ordinary session or an active Worker. Each phase is recorded
// separately: registration, delivery, reply, and actual execution. Without
// execution evidence the execution phase stays unknown — a reply is a sourced
// external suggestion, never proof that anything ran.
type ProjectSessionReview struct {
	RequestID             string                           `json:"request_id"`
	AccountID             string                           `json:"-"`
	NodeID                string                           `json:"node_id"`
	RootID                string                           `json:"root_id"`
	ProjectID             string                           `json:"project_id"`
	SessionKey            string                           `json:"session_key"` // exact session ID, never a display name
	ProjectRootInstance   string                           `json:"-"`
	ProjectRevision       int64                            `json:"-"`
	ProjectOwnerID        string                           `json:"-"`
	ProjectMainSessionKey string                           `json:"-"`
	TaskID                string                           `json:"-"` // exact managed task for worker-targeted requests
	WorkerRunID           string                           `json:"-"`
	WorkerNodeID          string                           `json:"-"`
	ExecutionGen          int64                            `json:"-"`
	BindingVersion        int64                            `json:"-"`
	InputHash             string                           `json:"-"`
	DeliveryState         string                           `json:"delivery_state"`
	Attempts              int                              `json:"attempts"`
	LastError             string                           `json:"last_error,omitempty"`
	RegisteredAt          string                           `json:"registered_at"`
	DeliveredAt           string                           `json:"delivered_at,omitempty"`
	RepliedAt             string                           `json:"replied_at,omitempty"`
	ReplyHash             string                           `json:"-"`
	ReplySession          string                           `json:"reply_session,omitempty"`
	WakeMessageID         string                           `json:"wake_message_id,omitempty"`
	RemoteRoute           *ProjectSessionReviewRemoteRoute `json:"-"`
	UpdatedAt             string                           `json:"updated_at"`
}

// ProjectSessionReviewStatus is the queryable view. Execution is reported
// separately from the other phases and stays "unknown" until durable evidence
// exists; this round records no execution evidence at all.
type ProjectSessionReviewStatus struct {
	TargetNode    string `json:"target_node_id,omitempty"`
	TargetRoot    string `json:"target_root_id,omitempty"`
	PeerDelivery  string `json:"peer_delivery,omitempty"`
	RequestID     string `json:"request_id"`
	State         string `json:"state"`
	NodeID        string `json:"node_id"`
	RootID        string `json:"root_id"`
	ProjectID     string `json:"project_id"`
	SessionKey    string `json:"session_key"`
	TaskID        string `json:"-"`
	RegisteredAt  string `json:"registered_at"`
	DeliveredAt   string `json:"delivered_at,omitempty"`
	RepliedAt     string `json:"replied_at,omitempty"`
	ReplyReceived bool   `json:"reply_received"`
	Execution     string `json:"execution"`
	LastError     string `json:"last_error,omitempty"`
	WakeMessageID string `json:"wake_message_id,omitempty"`
}

// ProjectSessionReviewRequest carries the server-verified identity of one
// review request. Node/Root/Project/Session are resolved server-side; a
// display name never substitutes for the session ID.
type ProjectSessionReviewRequest struct {
	RequestID             string
	AccountID             string
	NodeID                string
	RootID                string
	ProjectID             string
	SessionKey            string
	ProjectRootInstance   string
	ProjectRevision       int64
	ProjectOwnerID        string
	ProjectMainSessionKey string
	TaskID                string
	WorkerRunID           string
	WorkerNodeID          string
	ExecutionGen          int64
	BindingVersion        int64
	Input                 string
	RemoteRoute           *ProjectSessionReviewRemoteRoute
}

// ProjectSessionReviewReply is one correlated return from the reviewed session.
// Origin fields are stamped server-side from the caller identity, never taken
// from the reply body.
type ProjectSessionReviewReply struct {
	RequestID  string
	AccountID  string
	NodeID     string
	SessionKey string
	TaskID     string // non-empty only for an active managed worker session
	Body       string
}

const (
	projectSessionReviewSource   = "project-session-review"
	projectSessionReviewTimeline = "project-session-review"
	ProjectSessionReviewMaxBody  = 64 << 10
)

var (
	ErrProjectSessionReviewNotFound       = errors.New("project session review: request not found")
	ErrProjectSessionReviewOriginMismatch = errors.New("project session review: reply origin does not match the request")
	ErrProjectSessionReviewConflict       = errors.New("project session review: request identity conflict")
	ErrProjectSessionReviewNotDispatched  = errors.New("project session review: request was not dispatched")
)

func projectSessionReviewSchema(ctx context.Context, store *TaskStore) error {
	_, err := store.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_session_reviews (
 request_id TEXT PRIMARY KEY, account_id TEXT NOT NULL, node_id TEXT NOT NULL,
 root_id TEXT NOT NULL, project_id TEXT NOT NULL, session_key TEXT NOT NULL,
 task_id TEXT NOT NULL DEFAULT '',
 project_root_instance TEXT NOT NULL DEFAULT '', project_revision INTEGER NOT NULL DEFAULT 0,
 project_owner_id TEXT NOT NULL DEFAULT '', project_main_session_key TEXT NOT NULL DEFAULT '',
 worker_run_id TEXT NOT NULL DEFAULT '', worker_node_id TEXT NOT NULL DEFAULT '',
 execution_gen INTEGER NOT NULL DEFAULT 0, binding_version INTEGER NOT NULL DEFAULT 0,
 input_hash TEXT NOT NULL, delivery_state TEXT NOT NULL DEFAULT '',
 attempts INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '',
 registered_at TEXT NOT NULL, delivered_at TEXT NOT NULL DEFAULT '',
 replied_at TEXT NOT NULL DEFAULT '', reply_hash TEXT NOT NULL DEFAULT '',
 reply_session TEXT NOT NULL DEFAULT '', wake_message_id TEXT NOT NULL DEFAULT '',
 remote_route_json TEXT,
 updated_at TEXT NOT NULL)`)
	if err != nil {
		return err
	}
	rows, err := store.db.QueryContext(ctx, `PRAGMA table_info(project_session_reviews)`)
	if err != nil {
		return err
	}
	columns := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, kind string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &kind, &notnull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		columns[name] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, col := range []struct{ name, ddl string }{
		{"task_id", `TEXT NOT NULL DEFAULT ''`},
		{"project_root_instance", `TEXT NOT NULL DEFAULT ''`},
		{"project_revision", `INTEGER NOT NULL DEFAULT 0`},
		{"project_owner_id", `TEXT NOT NULL DEFAULT ''`},
		{"project_main_session_key", `TEXT NOT NULL DEFAULT ''`},
		{"worker_run_id", `TEXT NOT NULL DEFAULT ''`},
		{"worker_node_id", `TEXT NOT NULL DEFAULT ''`},
		{"execution_gen", `INTEGER NOT NULL DEFAULT 0`},
		{"binding_version", `INTEGER NOT NULL DEFAULT 0`},
		{"remote_route_json", `TEXT`},
	} {
		if columns[col.name] {
			continue
		}
		if _, err := store.db.ExecContext(ctx, `ALTER TABLE project_session_reviews ADD COLUMN `+col.name+` `+col.ddl); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
				return err
			}
		}
	}
	return nil
}

const projectSessionReviewCols = `request_id, account_id, node_id, root_id, project_id, session_key, project_root_instance, project_revision,
 project_owner_id, project_main_session_key, task_id,
 worker_run_id, worker_node_id, execution_gen, binding_version,
 input_hash, delivery_state, attempts, last_error, registered_at, delivered_at, replied_at,
 reply_hash, reply_session, wake_message_id, remote_route_json, updated_at`

func scanProjectSessionReview(row *sql.Row) (ProjectSessionReview, error) {
	var out ProjectSessionReview
	var routeJSON sql.NullString
	err := row.Scan(&out.RequestID, &out.AccountID, &out.NodeID, &out.RootID, &out.ProjectID,
		&out.SessionKey, &out.ProjectRootInstance, &out.ProjectRevision, &out.ProjectOwnerID, &out.ProjectMainSessionKey,
		&out.TaskID, &out.WorkerRunID, &out.WorkerNodeID, &out.ExecutionGen, &out.BindingVersion,
		&out.InputHash, &out.DeliveryState, &out.Attempts, &out.LastError,
		&out.RegisteredAt, &out.DeliveredAt, &out.RepliedAt, &out.ReplyHash, &out.ReplySession,
		&out.WakeMessageID, &routeJSON, &out.UpdatedAt)
	if err == nil && routeJSON.Valid {
		var route ProjectSessionReviewRemoteRoute
		if decodeErr := json.Unmarshal([]byte(routeJSON.String), &route); decodeErr != nil {
			return out, fmt.Errorf("project session review: invalid remote route: %w", decodeErr)
		}
		out.RemoteRoute = &route
	}
	return out, err
}

func projectSessionReviewHash(body string) string {
	sum := sha256.Sum256([]byte(body))
	return fmt.Sprintf("%x", sum[:])
}

// RegisterProjectSessionReview is idempotent by stable request number: a retry
// carrying the same verified identity and the same request text returns the
// stored row instead of minting a new one. A different identity or text under a
// used request number is a conflict, never a silent rewrite.
func (s *Service) RegisterProjectSessionReview(ctx context.Context, req ProjectSessionReviewRequest) (ProjectSessionReview, bool, error) {
	if s == nil {
		return ProjectSessionReview{}, false, errors.New("mindfs service not initialized")
	}
	for _, field := range []string{req.RequestID, req.AccountID, req.NodeID, req.RootID, req.ProjectID, req.SessionKey} {
		if strings.TrimSpace(field) == "" {
			return ProjectSessionReview{}, false, errors.New("project session review: incomplete request identity")
		}
	}
	if (req.TaskID == "" && (req.WorkerRunID != "" || req.WorkerNodeID != "" || req.ExecutionGen != 0 || req.BindingVersion != 0)) ||
		(req.TaskID != "" && (req.WorkerRunID == "" || req.WorkerNodeID == "")) {
		return ProjectSessionReview{}, false, errors.New("project session review: incomplete worker binding")
	}
	routeJSON, err := projectSessionReviewRouteJSON(req.RemoteRoute)
	if err != nil || !remoteReviewRouteMatchesRequest(req.RemoteRoute, req) {
		return ProjectSessionReview{}, false, ErrProjectSessionReviewConflict
	}
	if strings.TrimSpace(req.Input) == "" || len(req.Input) > ProjectSessionReviewMaxBody {
		return ProjectSessionReview{}, false, errors.New("project session review: review request text missing or too large")
	}
	store, err := s.taskStore(req.RootID)
	if err != nil {
		return ProjectSessionReview{}, false, err
	}
	remoteTarget := req.RemoteRoute != nil && req.RemoteRoute.TargetRef.NodeID == req.NodeID && req.RemoteRoute.TargetRef.RootID == req.RootID
	var main ProjectContext
	found := false
	if !remoteTarget {
		main, found, err = s.ResolveProjectContext(ctx, req.RootID, req.ProjectID, ProjectMainContextKey)
		if err != nil {
			return ProjectSessionReview{}, false, err
		}
	}
	if !found && !remoteTarget {
		return ProjectSessionReview{}, false, fmt.Errorf("project session review: project main context unavailable")
	}
	if found {
		if (req.ProjectRootInstance != "" && req.ProjectRootInstance != main.RootInstance) ||
			(req.ProjectRevision != 0 && req.ProjectRevision != main.Revision) ||
			(req.ProjectOwnerID != "" && req.ProjectOwnerID != main.OwnerID) ||
			(req.ProjectMainSessionKey != "" && req.ProjectMainSessionKey != main.SessionKey) {
			return ProjectSessionReview{}, false, ErrProjectSessionReviewConflict
		}
		req.ProjectRootInstance, req.ProjectRevision = main.RootInstance, main.Revision
		req.ProjectOwnerID, req.ProjectMainSessionKey = main.OwnerID, main.SessionKey
	}
	if err := projectSessionReviewSchema(ctx, store); err != nil {
		return ProjectSessionReview{}, false, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	hash := projectSessionReviewHash(req.Input)
	res, err := store.db.ExecContext(ctx, `INSERT OR IGNORE INTO project_session_reviews
 (request_id, account_id, node_id, root_id, project_id, session_key, project_root_instance, project_revision,
 project_owner_id, project_main_session_key, task_id, worker_run_id,
 worker_node_id, execution_gen, binding_version, input_hash, remote_route_json, registered_at, updated_at)
 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, req.RequestID, req.AccountID, req.NodeID, req.RootID,
		req.ProjectID, req.SessionKey, req.ProjectRootInstance, req.ProjectRevision, req.ProjectOwnerID, req.ProjectMainSessionKey,
		req.TaskID, req.WorkerRunID, req.WorkerNodeID,
		req.ExecutionGen, req.BindingVersion, hash, nullableReviewRoute(routeJSON), now, now)
	if err != nil {
		return ProjectSessionReview{}, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return ProjectSessionReview{}, false, err
	}
	row, err := scanProjectSessionReview(store.db.QueryRowContext(ctx,
		`SELECT `+projectSessionReviewCols+` FROM project_session_reviews WHERE request_id=?`, req.RequestID))
	if err != nil {
		return ProjectSessionReview{}, false, err
	}
	if n == 0 && (row.AccountID != req.AccountID || row.NodeID != req.NodeID || row.RootID != req.RootID ||
		row.ProjectID != req.ProjectID || row.SessionKey != req.SessionKey || row.ProjectRootInstance != req.ProjectRootInstance ||
		row.ProjectRevision != req.ProjectRevision || row.ProjectOwnerID != req.ProjectOwnerID ||
		row.ProjectMainSessionKey != req.ProjectMainSessionKey || row.TaskID != req.TaskID ||
		row.WorkerRunID != req.WorkerRunID || row.WorkerNodeID != req.WorkerNodeID ||
		row.ExecutionGen != req.ExecutionGen || row.BindingVersion != req.BindingVersion || row.InputHash != hash ||
		!sameReviewRouteJSON(row.RemoteRoute, routeJSON)) {
		return ProjectSessionReview{}, false, fmt.Errorf("%w: %s", ErrProjectSessionReviewConflict, req.RequestID)
	}
	return row, n > 0, nil
}

// SettleProjectSessionReviewDelivery records the durable delivery outcome.
// state is "submitted" (asynchronous injection started, delivery not yet
// confirmed), "delivered" (a durable receipt confirms completion) or
// "unknown" (the outcome cannot be established). Registered and unknown rows
// accept every outcome; a submitted row accepts re-settlement, promotion to
// delivered, or a newly confirmed unknown outcome — never a downgrade of a
// confirmed delivery; delivered is terminal here. replied rows are untouchable
// (WHERE replied_at is empty). No outcome here ever triggers a re-delivery; the
// caller reports the state actually persisted by reading the row back.
func (s *Service) SettleProjectSessionReviewDelivery(ctx context.Context, rootID, requestID, state, lastErr string) (ProjectSessionReview, error) {
	if state != "submitted" && state != "delivered" && state != "unknown" {
		return ProjectSessionReview{}, errors.New("project session review: invalid delivery state")
	}
	store, err := s.taskStore(rootID)
	if err != nil {
		return ProjectSessionReview{}, err
	}
	if err := projectSessionReviewSchema(ctx, store); err != nil {
		return ProjectSessionReview{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	deliveredAt := ""
	if state == "delivered" {
		deliveredAt = now
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE project_session_reviews
 SET delivery_state=?, last_error=?,
 delivered_at=CASE WHEN ?='' THEN delivered_at ELSE COALESCE(NULLIF(delivered_at,''),?) END,
 attempts=attempts+1, updated_at=?
 WHERE request_id=? AND replied_at='' AND (delivery_state IN ('','unknown','dispatching')
   OR (delivery_state='submitted' AND ? IN ('submitted','delivered','unknown')))`,
		state, lastErr, deliveredAt, deliveredAt, now, requestID, state); err != nil {
		return ProjectSessionReview{}, err
	}
	return scanProjectSessionReview(store.db.QueryRowContext(ctx,
		`SELECT `+projectSessionReviewCols+` FROM project_session_reviews WHERE request_id=?`, requestID))
}

// ClaimProjectSessionReviewDelivery elects one process to inject a registered
// request. A concurrent replay sees dispatching and cannot steer a Worker twice.
func (s *Service) ClaimProjectSessionReviewDelivery(ctx context.Context, rootID, requestID string) (ProjectSessionReview, bool, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return ProjectSessionReview{}, false, err
	}
	if err := projectSessionReviewSchema(ctx, store); err != nil {
		return ProjectSessionReview{}, false, err
	}
	res, err := store.db.ExecContext(ctx, `UPDATE project_session_reviews SET delivery_state='dispatching', updated_at=?
 WHERE request_id=? AND delivery_state='' AND replied_at=''`, time.Now().UTC().Format(time.RFC3339Nano), requestID)
	if err != nil {
		return ProjectSessionReview{}, false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return ProjectSessionReview{}, false, err
	}
	row, err := scanProjectSessionReview(store.db.QueryRowContext(ctx,
		`SELECT `+projectSessionReviewCols+` FROM project_session_reviews WHERE request_id=?`, requestID))
	return row, n == 1, err
}

func (s *Service) ReleaseProjectSessionReviewDelivery(ctx context.Context, rootID, requestID string) error {
	store, err := s.taskStore(rootID)
	if err != nil {
		return err
	}
	_, err = store.db.ExecContext(ctx, `UPDATE project_session_reviews SET delivery_state='', updated_at=?
 WHERE request_id=? AND delivery_state='dispatching' AND replied_at=''`, time.Now().UTC().Format(time.RFC3339Nano), requestID)
	return err
}

// ProjectSessionReviewStatus reports each phase separately. Execution stays
// "unknown" without durable evidence; delivery_state "unknown" is a delivery
// outcome problem, not an execution claim.
