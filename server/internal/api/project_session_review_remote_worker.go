package api

import (
	"context"
	"errors"
	"strings"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/mindfs"
	"mindfs/server/internal/session"
)

// projectReviewWorkerSnapshot is the wire representation of one execution.
// RunflowNode.NodeID is a graph identifier; WorkerNodeID identifies the row.
type projectReviewWorkerSnapshot struct {
	TaskID         string `json:"task_id"`
	RunID          string `json:"run_id"`
	WorkerNodeID   string `json:"worker_node_id"`
	SessionKey     string `json:"session_key"`
	ExecutionGen   int64  `json:"execution_gen"`
	BindingVersion int64  `json:"binding_version"`
}

func reviewWorkerSnapshot(task string, n mindfs.RunflowNode) projectReviewWorkerSnapshot {
	return projectReviewWorkerSnapshot{task, n.RunID, n.ID, n.SessionKey, n.ExecutionGen, n.BindingVersion}
}

// remoteReviewWorker resolves only an explicitly mapped local execution root.
// It does not require or create a project main context on the execution node.
func (h *HTTPHandler) remoteReviewWorker(ctx context.Context, ref controlsync.ProjectRef, account, key string) (projectReviewWorkerSnapshot, mindfs.RunflowNode, error) {
	fail := func() (projectReviewWorkerSnapshot, mindfs.RunflowNode, error) {
		return projectReviewWorkerSnapshot{}, mindfs.RunflowNode{}, errors.New("project review worker unavailable")
	}
	if h == nil || h.AppContext == nil || h.AppContext.Kanban == nil || h.ProjectRefs == nil || !h.activePeerAccount(account) ||
		ref.NodeID == "" || ref.NodeID != h.sessionLinkNode() || ref.RootID == "" || ref.ProjectID == "" || ref.RootInstance == "" || ref.Revision <= 0 || key == "" || key != strings.TrimSpace(key) {
		return fail()
	}
	current, err := h.ProjectRefs.ResolveProjectRef(ref.NodeID, ref.RootID)
	if err != nil || current != ref {
		return fail()
	}
	task, node, found, active, err := h.AppContext.Kanban.ProjectSessionReviewWorkerBinding(ctx, ref.RootID, key)
	if err != nil || !found || !active || task == "" {
		return fail()
	}
	binding, found, err := h.AppContext.Kanban.ProjectContextForTask(ctx, ref.RootID, task)
	if err != nil || !found || binding.Ref != ref || binding.TaskID != task {
		return fail()
	}
	id, check := h.AppContext.WorkerChannel(ctx, agentgw.CallerIdentity{UserID: account, NodeName: h.NodeName, RootID: ref.RootID, SessionKey: key, TaskID: task}, node.ID)
	if check == nil || !check() || id.Role != agentgw.RoleWorker || id.TaskID != task || id.RunflowID != node.RunID || id.RunflowNodeID != node.ID ||
		!id.WorkerBound || id.WorkerExecutionGen != node.ExecutionGen || id.WorkerBindingVersion != node.BindingVersion {
		return fail()
	}
	store, err := h.AppContext.Kanban.TaskStoreForRoot(ref.RootID)
	if err != nil {
		return fail()
	}
	run, err := store.RunflowByID(ctx, node.RunID)
	if err != nil || run == nil || run.TaskID != task {
		return fail()
	}
	if files, err := workflowWorkerFiles(run, node.NodeID); err != nil || files != nil {
		return fail()
	}
	manager, err := h.AppContext.GetSessionManager(ref.RootID)
	if err != nil {
		return fail()
	}
	meta, err := manager.GetMeta(ctx, key)
	if err != nil || meta == nil || meta.Key != key || meta.Type != session.TypeChat || meta.ParentSessionKey != "" || meta.ClosedAt != nil || meta.ArchivedAt != nil || (meta.TaskID != "" && meta.TaskID != task) {
		return fail()
	}
	if !check() {
		return fail()
	}
	return reviewWorkerSnapshot(task, node), node, nil
}
