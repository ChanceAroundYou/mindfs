package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	at "mindfs/server/internal/agent/types"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/mindfs"
)

// worker_files is an opt-in request for the restricted tool set. A graph
// author can request access, never grant it. Fail closed on malformed lists.
func workflowWorkerFiles(run *mindfs.Runflow, nodeID string) ([]string, error) {
	for _, node := range run.Graph.Nodes {
		if node.ID != nodeID {
			continue
		}
		raw, ok := node.Params["worker_files"]
		if !ok {
			return nil, nil
		}
		data, err := json.Marshal(raw)
		var files []string
		if err != nil || json.Unmarshal(data, &files) != nil {
			return nil, at.ErrWorkerBoundaryInvalid
		}
		return files, at.ValidateWorkerFiles(files)
	}
	return nil, at.ErrWorkerBoundaryInvalid
}

func (s *AppContext) WorkflowBoundary(ctx context.Context, id agentgw.CallerIdentity, owner, workspace string) (*at.WorkerBoundary, error) {
	if owner == "" || s.Kanban == nil {
		return nil, nil
	}
	store, err := s.Kanban.TaskStoreForRoot(id.RootID)
	if err != nil {
		return nil, err
	}
	node, err := store.RunflowNodeByID(ctx, owner)
	if err != nil {
		return nil, err
	}
	run, err := store.RunflowByID(ctx, node.RunID)
	if err != nil {
		return nil, err
	}
	if run == nil {
		return nil, at.ErrWorkerBoundaryInvalid
	}
	files, err := workflowWorkerFiles(run, node.NodeID)
	if err != nil || files == nil {
		return nil, err
	}
	id, active := s.WorkerChannel(ctx, id, owner)
	if active == nil || !active() || id.UserID == "" {
		return nil, at.ErrWorkerBoundaryRevoked
	}
	delegation := "wf-" + rand.Text()
	life := mindfs.NewPendingAskApprovalLifecycle(s.Kanban, s.RuntimeUserID)
	scope := map[string]any{"files": files, "workspace": workspace, "run": node.RunID, "node": node.ID, "generation": node.ExecutionGen, "delegation": delegation}
	ask, _, err := life.CreateOrReplayTaskApproval(ctx, mindfs.TaskApprovalRequest{
		UserID: id.UserID, OriginRootID: id.RootID, OriginTaskID: id.TaskID, OriginNode: id.NodeName, OriginSession: id.SessionKey,
		CallerAgent: id.Agent, CallerRole: string(id.Role), ActionKind: "worker_files", DecisionID: delegation,
		Summary: fmt.Sprintf("本次执行允许 Worker 读取并覆盖 %s 中的 %s", workspace, strings.Join(files, "、")),
		Reason:  "本次执行可改指定文本文件，另可向项目负责人申请其他已登记项目内普通资料的读写权限。无 Shell 或删除权限。", Payload: scope, Precondition: scope})
	if err != nil {
		return nil, err
	}
	s.PendingApprovalChanged(ctx, ask)
	timer := time.NewTicker(time.Second)
	defer timer.Stop()
	approved := func() bool {
		return ask.Status == mindfs.PendingAskStatusApproved && ask.DecidedBy == mindfs.PendingAskActorUser && ask.DecisionID == delegation && ask.UserID == id.UserID
	}
	for !approved() {
		if ask.Status != mindfs.PendingAskStatusPending || !active() {
			return nil, at.ErrWorkerBoundaryRevoked
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
		ask, err = life.GetTaskApproval(ctx, ask.ID)
		if err != nil {
			return nil, err
		}
	}
	if err = s.Kanban.BindStopScopeWorker(ctx, id.RootID, id.TaskID, owner, delegation, id.SessionKey); err != nil {
		return nil, err
	}
	if !active() {
		return nil, at.ErrWorkerBoundaryRevoked
	}
	source := mindfs.WorkerResourceSource{Workspace: workspace, RootID: id.RootID, TaskID: id.TaskID, SessionKey: id.SessionKey, NodeRunID: node.ID, UserID: id.UserID, DelegationID: delegation, ApprovalID: ask.ID}
	resourceActive := func() bool {
		if s.Auth == nil || s.RuntimeUserID() != id.UserID {
			return false
		}
		user, err := s.Auth.Get(id.UserID)
		if err != nil || user.Disabled {
			return false
		}
		if !active() {
			return false
		}
		latest, e := life.GetTaskApproval(ctx, ask.ID)
		return e == nil && latest.Status == mindfs.PendingAskStatusApproved && latest.DecidedBy == mindfs.PendingAskActorUser && latest.DecisionID == delegation && latest.UserID == id.UserID
	}
	return &at.WorkerBoundary{Duty: at.WorkerDutyWrite, Actor: id.SessionKey, WorkspaceRoot: workspace, Files: files, DelegationID: delegation,
		ResourceHandler: func(c context.Context, op at.WorkerResourceOperation) (string, error) {
			return s.Kanban.ExecuteWorkerResource(c, source, op, resourceActive)
		},
		Approval: func(c context.Context, req at.WorkerApprovalRequest) (at.WorkerApprovalDecision, error) {
			if !active() || req.DelegationID != delegation || req.Actor != id.SessionKey || c.Err() != nil {
				return at.WorkerApprovalDeny, at.ErrWorkerBoundaryRevoked
			}
			latest, e := life.GetTaskApproval(c, ask.ID)
			if e != nil || latest.Status != mindfs.PendingAskStatusApproved || latest.DecisionID != delegation {
				return at.WorkerApprovalDeny, e
			}
			return at.WorkerApprovalAllow, nil
		}}, nil
}
