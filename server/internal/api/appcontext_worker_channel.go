package api

import (
	"context"
	"time"

	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/mindfs"
)

// WorkerChannel is resolved against the local execution store, including a
// reused chat whose original metadata does not carry the current task ID.
// An absent/retired node cannot become an ordinary chat by dropping its ID.
func (s *AppContext) WorkerChannel(ctx context.Context, id agentgw.CallerIdentity, owner string) (agentgw.CallerIdentity, func() bool) {
	if s.Kanban == nil || owner == "" {
		return id, nil
	}
	store, err := s.Kanban.TaskStoreForRoot(id.RootID)
	if err != nil {
		return id, nil
	}
	node, err := store.RunflowNodeByID(ctx, owner)
	if err != nil || node.SessionKey != id.SessionKey || (id.Agent != "" && node.Agent != "" && id.Agent != node.Agent) || node.Status != mindfs.RunflowNodeRunning {
		return id, nil
	}
	run, err := store.RunflowByID(ctx, node.RunID)
	if err != nil || run == nil || run.TaskID == "" || (id.TaskID != "" && id.TaskID != run.TaskID) {
		return id, nil
	}
	id.Role = agentgw.RoleWorker
	id.WorkerBound, id.WorkerExecutionGen, id.WorkerBindingVersion = true, node.ExecutionGen, node.BindingVersion
	id.TaskID, id.RunflowID, id.RunflowNodeID = run.TaskID, run.ID, node.ID
	active := func() bool {
		check, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		current, err := store.RunflowNodeByID(check, owner)
		if err != nil || !sameWorkerExecution(node, current) {
			return false
		}
		task, err := store.GetTask(check, id.TaskID)
		if err != nil || task.Status != mindfs.StatusRunning || task.ArchivedAt != "" {
			return false
		}
		bound, err := store.BoundRunflowID(check, id.TaskID)
		return err == nil && bound == id.RunflowID && check.Err() == nil
	}
	return id, active
}

func sameWorkerExecution(want, got mindfs.RunflowNode) bool {
	return got.ID == want.ID && got.RunID == want.RunID && got.Status == mindfs.RunflowNodeRunning && got.SessionKey == want.SessionKey && got.Agent == want.Agent && got.ExecutionGen == want.ExecutionGen && got.BindingVersion == want.BindingVersion
}
