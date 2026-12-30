package kanban

import (
	"context"
	"fmt"
	"strconv"
)

const PendingAskActionProjectStartWorkflow = "project.start_workflow"

// 只存本机决定输入，不存审批状态。审批、认领与执行结果仍由 pending_asks 管理。
type projectActionSnapshot struct {
	DecisionID      string
	ExpectedVersion int64
	Payload         string
}

func (snap projectActionSnapshot) save(ctx context.Context, store *TaskStore, id string) error {
	if _, err := store.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS project_action_snapshots (
 request_id TEXT PRIMARY KEY, decision_id TEXT NOT NULL, expected_version INTEGER NOT NULL,
 payload_json TEXT NOT NULL)`); err != nil {
		return err
	}
	_, err := store.db.ExecContext(ctx, `INSERT INTO project_action_snapshots
 (request_id,decision_id,expected_version,payload_json) VALUES (?,?,?,?) ON CONFLICT(request_id) DO NOTHING`, id, snap.DecisionID, snap.ExpectedVersion, snap.Payload)
	if err != nil {
		return err
	}
	saved, err := loadProjectActionSnapshot(ctx, store, id)
	if err != nil {
		return err
	}
	if saved != snap {
		return fmt.Errorf("%w: original decision snapshot differs", ErrProjectActionSubmitConflict)
	}
	return nil
}

func loadProjectActionSnapshot(ctx context.Context, store *TaskStore, id string) (projectActionSnapshot, error) {
	return loadProjectActionSnapshotFrom(ctx, store.db, id)
}

func loadProjectActionSnapshotFrom(ctx context.Context, q queryRower, id string) (projectActionSnapshot, error) {
	var snap projectActionSnapshot
	err := q.QueryRowContext(ctx, `SELECT decision_id,expected_version,payload_json FROM project_action_snapshots WHERE request_id=?`, id).Scan(&snap.DecisionID, &snap.ExpectedVersion, &snap.Payload)
	return snap, err
}

func (snap projectActionSnapshot) approval(i ProjectActionIntent) TaskApprovalRequest {
	if isCloseoutScope(i.Scope) {
		return snap.closeoutApproval(i)
	}
	return snap.baseApproval(i)
}

func (snap projectActionSnapshot) baseApproval(i ProjectActionIntent) TaskApprovalRequest {
	return TaskApprovalRequest{
		UserID: i.ActorID, OriginNode: i.NodeID, OriginRootID: i.RootID, OriginTaskID: i.TaskID,
		CallerRole: "router", TargetRootID: i.RootID, TargetNode: i.NodeID,
		ActionKind: PendingAskActionProjectStartWorkflow, DecisionID: i.RequestID,
		Summary: "批准启动此任务的工作流", Reason: "仅按原申请中的任务和工作流执行一次。",
		Payload: map[string]any{"request_id": i.RequestID, "action_id": i.ActionID},
		Precondition: map[string]any{"intent_hash": i.PayloadHash, "graph_digest": i.GraphDigest,
			"snapshot_hash": projectPayloadHash(snap.Payload), "cutover_generation": strconv.FormatInt(i.CutoverGeneration, 10)},
	}
}

func (s *Service) requestProjectActionApproval(ctx context.Context, store *TaskStore, i ProjectActionIntent, snap projectActionSnapshot) error {
	if err := snap.save(ctx, store, i.RequestID); err != nil {
		return err
	}
	if user := s.ApprovalUser(); user != "" && user != i.ActorID {
		return ErrPendingAskUnauthorized
	}
	creator := s.ApprovalCreator()
	// A configured approval channel may require a human decision even for
	// routine work. It cannot turn a mandatory approval into an automatic one.
	policy, explicit := creator.(interface {
		RequiresProjectApproval(TaskApprovalRequest) bool
	})
	if routineProjectAction(i, snap) && !(explicit && policy.RequiresProjectApproval(snap.approval(i))) {
		return s.applyProjectOwnerPolicy(ctx, store, i, snap)
	}
	if creator == nil {
		if i.PilotExpiresNS < 0 {
			return fmt.Errorf("%w: approval_channel_missing", ErrProjectActionNotAuthorized)
		}
		return nil
	}
	id, err := creator.CreateTaskApproval(ctx, snap.approval(i))
	if err != nil || id == "" {
		return err
	}
	// 中止本回合的提交，执行仍仅由原审批卡恢复。
	return &projectApprovalRequested{ApprovalID: id, ActionID: i.ActionID, TaskID: i.TaskID}
}

type projectApprovalRequested struct {
	ApprovalID string `json:"approval_id"`
	ActionID   string `json:"action_id"`
	TaskID     string `json:"task_id"`
}

func (e *projectApprovalRequested) Error() string { return "project action: approval requested" }
