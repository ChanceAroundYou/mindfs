package mindfs

import (
	"context"
	"fmt"
)

// Omitted targets bind only to the single worker actually shown in an exact
// read this turn. An overview or a missing read is never sufficient.
type observedWorker struct {
	run, node, stamp string
}

func captureProjectWorker(ctx context.Context, store *TaskStore, id string, run *Runflow, out map[string]any) {
	turn, ok := ProjectContextTurnFromContext(ctx)
	if !ok {
		return
	}
	var single observedWorker
	defer func() {
		turn.mu.Lock()
		defer turn.mu.Unlock()
		if single.node == "" {
			delete(turn.observedWorkers, id)
			return
		}
		if turn.observedWorkers == nil {
			turn.observedWorkers = make(map[string]observedWorker)
		}
		turn.observedWorkers[id] = single
		out["single_worker"] = single.node
	}()
	if run == nil || run.TaskID != id || len(run.Graph.Nodes) != 1 || run.Graph.Nodes[0].Kind != NodeKindAgent {
		return
	}
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return
	}
	for nodeID, row := range workflowLatestTopLevelRunflowNodes(rows) {
		node, ok := workflowNodeByID(run.Graph, nodeID)
		if !ok || node.Kind != NodeKindAgent {
			continue
		}
		if single.node != "" {
			single = observedWorker{}
			return
		}
		stamp, err := projectControlTargetStamp(run, row)
		if err != nil {
			return
		}
		single = observedWorker{run.ID, row.ID, stamp}
	}
}

func implicitWorkerSnapshot(ctx context.Context, kind string, a projectCloseoutArgs) *observedWorker {
	if kind != "control_node" || a.NodeRunID != "" {
		return nil
	}
	w := readObservedWorker(ctx, a.TaskID)
	return &w
}

func readObservedWorker(ctx context.Context, id string) observedWorker {
	turn, ok := ProjectContextTurnFromContext(ctx)
	if !ok {
		return observedWorker{}
	}
	turn.mu.RLock()
	defer turn.mu.RUnlock()
	return turn.observedWorkers[id]
}

func resolveObservedWorker(ctx context.Context, store *TaskStore, run *Runflow, a *projectCloseoutArgs) error {
	w := readObservedWorker(ctx, a.TaskID)
	if w.node == "" || run == nil || run.ID != w.run || a.RunID != w.run {
		return fmt.Errorf("%w: 请精确查询 project_tasks，多个执行者需指定原节点", ErrProjectCutoverTargetMismatch)
	}
	row, err := store.RunflowNodeByID(ctx, w.node)
	if err != nil {
		return err
	}
	stamp, err := projectControlTargetStamp(run, row)
	if err != nil {
		return err
	}
	if stamp != w.stamp {
		return ErrProjectCutoverTargetMismatch
	}
	a.NodeRunID = w.node
	return nil
}

func validateWorkerSnapshot(ctx context.Context, original *observedWorker, id, stamp string) error {
	if original == nil {
		return nil
	}
	if old := readObservedWorker(ctx, id); old != *original || old.stamp == "" || old.stamp != stamp {
		return ErrProjectCutoverTargetMismatch
	}
	return nil
}
