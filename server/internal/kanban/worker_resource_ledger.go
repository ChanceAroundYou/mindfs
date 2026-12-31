package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"mindfs/server/internal/agent/types"
	"mindfs/server/internal/controlsync/projectref"
)

// WorkerResourceSource is filled by WorkflowBoundary, never decoded from model input.
type WorkerResourceSource struct {
	Workspace, RootID, TaskID, SessionKey, NodeRunID, UserID, DelegationID, ApprovalID string
}
type WorkerResourceGrant struct {
	RequestID, State, RootID, Directory, Mode string
	RootPath                                  string `json:"-"`
}
type workerResourceScope struct {
	Worker                                     WorkerResourceSource
	Main, Target                               ProjectContext
	Generation, Binding, Revision              int64
	Run, Directory, Mode, Purpose, RootVersion string
}
type workerResourceDecision struct {
	State     string `json:"state"`
	Turn      string `json:"turn,omitempty"`
	Reason    string `json:"reason,omitempty"`
	AllowedBy string `json:"allowed_by,omitempty"`
}
type WorkerResourceResolver func(context.Context, projectref.ProjectRef, string) (projectref.ProjectRef, error)

func (s *Service) SetWorkerResourceResolver(f WorkerResourceResolver) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workerResourceResolver = f
}

func (s *Service) resolveResourceTarget(ctx context.Context, main ProjectContext, project string) (ProjectContext, string, error) {
	s.mu.Lock()
	resolve := s.workerResourceResolver
	s.mu.Unlock()
	if resolve == nil || s.Roots == nil || project == "" {
		return ProjectContext{}, "", ErrProjectActionNotAuthorized
	}
	ref, err := resolve(ctx, main.Ref, project)
	if err != nil || ref.NodeID != main.NodeID || ref.ProjectID != project {
		return ProjectContext{}, "", ErrProjectActionNotAuthorized
	}
	target, ok, err := s.ResolveProjectContext(ctx, ref.RootID, project, ProjectMainContextKey)
	if err != nil || !ok || target.Ref != ref {
		return ProjectContext{}, "", ErrProjectActionNotAuthorized
	}
	root, err := s.Roots.GetRoot(ref.RootID)
	if err != nil || root.RootPath == "" {
		return ProjectContext{}, "", ErrProjectActionNotAuthorized
	}
	return target, root.RootPath, nil
}

const resourceKind = "worker_resource"

func (w workerResourceScope) id() string {
	raw, _ := jsonMarshal(w)
	return "resource-" + projectPayloadHash(raw)
}

func (w workerResourceScope) valid(ctx context.Context, q messageQueueExecer) error {
	x, b := w.Worker, w.Main
	current, ok, err := lookupProjectContext(ctx, q, b.RootID, b.ProjectID, b.ContextKey)
	if err != nil || !ok || current != b {
		return types.ErrWorkerBoundaryRevoked
	}
	var active bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM tasks t JOIN task_execution_engines e ON e.task_id=t.id
 JOIN runflows r ON r.id=e.runflow_id AND r.task_id=t.id
 JOIN runflow_nodes n ON n.run_id=r.id
 JOIN stop_scope_workers sw ON sw.task_id=t.id AND sw.root_id=t.root_id AND sw.runflow_node_id=n.id
 JOIN pending_asks a ON a.task_id=t.id AND a.root_id=t.root_id AND a.decision_id=sw.delegation_id
 JOIN project_contexts c ON c.root_id=t.root_id AND c.task_id=t.id
 WHERE t.root_id=? AND t.id=? AND t.status='running' AND t.archived_at=''
 AND r.id=? AND n.id=? AND n.status='running' AND n.session_key=?
 AND n.execution_gen=? AND n.binding_version=? AND r.revision=?
 AND sw.state='bound' AND sw.session_key=n.session_key AND sw.delegation_id=?
 AND a.id=? AND a.user_id=? AND a.action_kind='worker_files' AND a.status='approved' AND a.decided_by=?
 AND c.project_id=? AND c.owner_id=? AND c.root_instance=? AND c.revision=? AND c.node_id=?
 AND NOT EXISTS(SELECT 1 FROM project_stops WHERE project_id=c.project_id AND root_id=c.root_id AND node_id=c.node_id AND state='confirmed' AND action_id IN ('',?,?)))`,
		x.RootID, x.TaskID, w.Run, x.NodeRunID, x.SessionKey, w.Generation, w.Binding, w.Revision, x.DelegationID, x.ApprovalID, x.UserID, PendingAskActorUser, b.ProjectID, b.OwnerID, b.RootInstance, b.Revision, b.NodeID, w.id(), x.DelegationID).Scan(&active)
	if err != nil {
		return err
	}
	if !active {
		return types.ErrWorkerBoundaryRevoked
	}
	return nil
}

func resourceReceipt(ctx context.Context, q messageQueueExecer, id string) (workerResourceScope, workerResourceDecision, error) {
	var scope workerResourceScope
	var receipt workerResourceDecision
	var raw, res string
	err := q.QueryRowContext(ctx, "SELECT payload_json,receipt_json FROM project_target_receipts WHERE request_id=? AND kind=?", id, resourceKind).Scan(&raw, &res)
	if err != nil || json.Unmarshal([]byte(raw), &scope) != nil || scope.id() != id || json.Unmarshal([]byte(res), &receipt) != nil {
		return scope, receipt, types.ErrWorkerBoundaryRevoked
	}
	return scope, receipt, nil
}

func (s *Service) requestWorkerResource(ctx context.Context, store *TaskStore, x WorkerResourceSource, op types.WorkerResourceOperation) (string, error) {
	if types.ValidateWorkerFiles([]string{op.Directory}) != nil || routerReadSensitivePath(op.Directory) || strings.TrimSpace(op.Purpose) == "" || len(op.Purpose) > 1024 || (op.Mode != "read" && op.Mode != "write") {
		return "", types.ErrWorkerBoundaryInvalid
	}
	if _, bad := redactRouterReadContent(op.Purpose); bad {
		return "", ErrRouterReadSensitive
	}
	task, ok, err := s.ProjectContextForTask(ctx, x.RootID, x.TaskID)
	if err != nil || !ok {
		return "", types.ErrWorkerBoundaryRevoked
	}
	main, ok, err := s.ResolveProjectContext(ctx, x.RootID, task.ProjectID, ProjectMainContextKey)
	if err != nil || !ok || task.Ref != main.Ref {
		return "", types.ErrWorkerBoundaryRevoked
	}
	target, root, err := s.resolveResourceTarget(ctx, main, op.ProjectID)
	if err != nil {
		return "", err
	}
	if x.Workspace == "" || routerReadWithinRoot(root, x.Workspace) || routerReadWithinRoot(x.Workspace, root) || sameRouterReadPath(root, x.Workspace) {
		return "", types.ErrWorkerWorkspaceOutside
	}
	n, err := store.RunflowNodeByID(ctx, x.NodeRunID)
	if err != nil {
		return "", err
	}
	run, err := store.RunflowByID(ctx, n.RunID)
	if err != nil || run == nil {
		return "", types.ErrWorkerBoundaryRevoked
	}
	scope := workerResourceScope{Worker: x, Main: main, Target: target, Run: n.RunID, Directory: op.Directory, Mode: op.Mode, Purpose: op.Purpose, RootVersion: projectPayloadHash(root), Generation: int64(n.ExecutionGen), Binding: int64(n.BindingVersion), Revision: int64(run.Revision)}
	payload, _ := jsonMarshal(scope)
	summary, _ := jsonMarshal(map[string]string{"project_id": op.ProjectID, "directory": op.Directory, "mode": op.Mode, "purpose": op.Purpose, "request_id": scope.id()})
	batch := TaskWakeBatch{RootID: x.RootID, RequestID: scope.id(), TaskWakeTarget: TaskWakeTarget{UserID: x.UserID, SessionKey: main.SessionKey}, Events: []TaskWakeEvent{{TaskID: x.TaskID, RunID: n.RunID, NodeRunID: n.ID, Reason: "worker_resource", EventID: scope.id(), Summary: summary}}}
	_, _, err = s.postProjectTaskEvent(ctx, main, batch, func(tx *sql.Tx) error {
		if err := scope.valid(ctx, tx); err != nil {
			return err
		}
		return insertResourceReceipt(ctx, tx, store, scope, scope.id(), resourceKind, payload, "pending")
	})
	return scope.id(), err
}

func insertResourceReceipt(ctx context.Context, q messageQueueExecer, store *TaskStore, w workerResourceScope, id, kind, payload, state string) error {
	b := w.Main
	raw, _ := jsonMarshal(workerResourceDecision{State: state})
	_, err := q.ExecContext(ctx, `INSERT INTO project_target_receipts (request_id,project_id,node_id,root_id,root_instance,revision,kind,payload_hash,payload_json,receipt_json,applied_at)
 VALUES (?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(request_id) DO NOTHING`, id, b.ProjectID, b.NodeID, b.RootID, b.RootInstance, b.Revision, kind, projectPayloadHash(payload), payload, raw, formatProjectTime(store.now()))
	return err
}

func (s *Service) ResolveWorkerResource(ctx context.Context, x WorkerResourceSource, op types.WorkerResourceOperation) (WorkerResourceGrant, error) {
	var g WorkerResourceGrant
	if x.UserID == "" || x.UserID != s.ApprovalUser() || x.ApprovalID == "" || x.DelegationID == "" {
		return g, types.ErrWorkerBoundaryRevoked
	}
	store, err := s.taskStore(x.RootID)
	if err != nil {
		return g, err
	}
	id := op.RequestID
	if op.Action == "request" {
		id, err = s.requestWorkerResource(ctx, store, x, op)
		if err != nil {
			return g, err
		}
	}
	scope, receipt, err := resourceReceipt(ctx, store.db, id)
	if err != nil || scope.Worker != x {
		return g, types.ErrWorkerBoundaryRevoked
	}
	if err = scope.valid(ctx, store.db); err != nil {
		return g, err
	}
	target, root, err := s.resolveResourceTarget(ctx, scope.Main, scope.Target.ProjectID)
	if err != nil || target != scope.Target || projectPayloadHash(root) != scope.RootVersion {
		return g, types.ErrWorkerBoundaryRevoked
	}
	targetStore, err := s.taskStore(target.RootID)
	if err != nil {
		return g, err
	}
	if err = scope.validTarget(ctx, targetStore.db); err != nil {
		return g, err
	}
	g = WorkerResourceGrant{RequestID: id, State: receipt.State, RootID: target.RootID, RootPath: root, Directory: scope.Directory, Mode: scope.Mode}
	if op.Action == "status" && op.OperationID != "" {
		err = store.db.QueryRowContext(ctx, "SELECT json_extract(receipt_json,'$.state') FROM project_target_receipts WHERE request_id=? AND kind='worker_document'", writeReceiptID(op)).Scan(&g.State)
		if errors.Is(err, sql.ErrNoRows) {
			g.State = "no_record"
			err = nil
		}
	}
	return g, err
}
func writeReceiptID(op types.WorkerResourceOperation) string {
	return "worker-write-" + projectPayloadHash(op.RequestID+"\x00"+op.OperationID)
}

func (s *Service) PublishWorkerResource(ctx context.Context, x WorkerResourceSource, op types.WorkerResourceOperation, publish func() error) error {
	if publish == nil || op.Content == nil || op.Action != "write" || op.OperationID == "" {
		return types.ErrWorkerBoundaryInvalid
	}
	g, err := s.ResolveWorkerResource(ctx, x, op)
	if err != nil || g.State != "allowed" || g.Mode != "write" {
		return types.ErrWorkerBoundaryRevoked
	}
	store, err := s.taskStore(x.RootID)
	if err != nil {
		return err
	}
	scope, _, err := resourceReceipt(ctx, store.db, g.RequestID)
	if err != nil {
		return err
	}
	id := writeReceiptID(op)
	payload, _ := jsonMarshal([]string{op.RequestID, op.OperationID, op.Path, op.Version, projectPayloadHash(*op.Content)})
	// Claim before rename, so a crash never makes a second publication eligible.
	b := scope.Main
	_, err = store.db.ExecContext(ctx, `INSERT INTO project_target_receipts (request_id,project_id,node_id,root_id,root_instance,revision,kind,payload_hash,payload_json,receipt_json,applied_at)
 VALUES (?,?,?,?,?,?,'worker_document',?,?,'{"state":"execution_unknown"}',?)`, id, b.ProjectID, b.NodeID, b.RootID, b.RootInstance, b.Revision, projectPayloadHash(payload), payload, formatProjectTime(store.now()))
	if err != nil {
		return ErrProjectActionSubmitConflict
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE project_target_receipts SET receipt_json='{"state":"published"}' WHERE request_id=? AND EXISTS(SELECT 1 FROM project_target_receipts WHERE request_id=? AND json_extract(receipt_json,'$.state')='allowed')`, id, g.RequestID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return types.ErrWorkerBoundaryRevoked
	}
	if err := scope.valid(ctx, tx); err != nil {
		return err
	}
	targetStore, err := s.taskStore(scope.Target.RootID)
	if err != nil {
		return err
	}
	targetTx := tx
	// A second connection to the device database cannot acquire our own
	// write lock. Only isolated stores on distinct files need another transaction.
	if targetStore.db != store.db && (store.dbPath == "" || targetStore.dbPath != store.dbPath) {
		targetTx, err = targetStore.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer targetTx.Rollback()
		// Hold the target binding and its stop ledger through publication.
		if _, err = targetTx.ExecContext(ctx, "UPDATE project_stops SET state=state WHERE 0"); err != nil {
			return err
		}
	}
	if err := scope.validTarget(ctx, targetTx); err != nil {
		return err
	}
	currentRoot, err := s.Roots.GetRoot(scope.Target.RootID)
	if err != nil || projectPayloadHash(currentRoot.RootPath) != scope.RootVersion {
		return types.ErrWorkerBoundaryRevoked
	}
	if err := publish(); err != nil {
		return err
	}
	if tx.Commit() != nil {
		return ErrProjectActionSubmitUnknown
	}
	return nil
}

func (w workerResourceScope) validTarget(ctx context.Context, q messageQueueExecer) error {
	b := w.Target
	current, ok, err := lookupProjectContext(ctx, q, b.RootID, b.ProjectID, b.ContextKey)
	if err != nil || !ok || current != b {
		return types.ErrWorkerBoundaryRevoked
	}
	var stopped bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_stops WHERE project_id=? AND root_id=? AND node_id=? AND state='confirmed' AND action_id IN ('',?))`, b.ProjectID, b.RootID, b.NodeID, w.id()).Scan(&stopped)
	if err != nil || stopped {
		return types.ErrWorkerBoundaryRevoked
	}
	return nil
}
