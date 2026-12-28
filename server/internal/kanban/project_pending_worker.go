package kanban

import (
	"context"
	"encoding/json"
	"errors"
)

// Project pending has two distinct audiences. Keep approvals account-scoped.
// Workflow questions can have no account, so resolve them only for the
// selected task, its current owner, run and worker session.
func projectPendingWorkerQuestions(ctx context.Context, turn *ProjectContextTurn, store *TaskStore, taskID, user string, offset int, out map[string]any) error {
	svc := turn.holder.service
	pilot := svc.taskPilot(turn.RootID, taskID)
	if pilot == nil || pilot.ActorID != user {
		return nil
	}
	if _, err := validateProjectDialogActionTarget(ctx, store, svc, pilot, projectDialogMainBinding(turn), taskID); err != nil {
		return nil
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	if task.ArchivedAt != "" || task.RootID != turn.RootID || isTerminalStatus(task.Status) {
		return nil
	}
	run, current, err := svc.runflowForTask(ctx, store, taskID)
	if err != nil {
		return err
	}
	if !current || run == nil || run.TaskID != taskID {
		return nil
	}
	asks, err := NewPendingAskStore(store.db).ListPendingAsks(ctx, PendingAskFilter{RootID: turn.RootID, TaskID: taskID, RunflowID: run.ID, Source: PendingAskSourceNode, Kind: PendingAskKindQuestion, Status: PendingAskStatusPending})
	if err != nil || len(asks) == 0 {
		return err
	}
	rows, err := store.ListRunflowNodes(ctx, run.ID)
	if err != nil {
		return err
	}
	latest := workflowLatestTopLevelRunflowNodes(rows)
	var entries []map[string]any
	used, skip := 0, offset
	for _, ask := range asks {
		row, ok := latest[ask.NodeID]
		if ask.UserID != "" && ask.UserID != user || !ok || !projectWorkerAskMatches(ask, row) {
			continue
		}
		if skip > 0 {
			skip--
			continue
		}
		entry := map[string]any{"ask_id": ask.ID, "node_id": ask.NodeID, "node_run_id": row.ID, "run_id": run.ID, "revision": run.Revision, "task_id": taskID}
		data, err := json.Marshal(ask.Questions)
		if err != nil {
			return err
		}
		if _, redacted := redactRouterReadContent(string(data)); redacted || len(data) > 10000 {
			entry["requires_user"] = true
		} else {
			entry["questions"] = ask.Questions
		}
		size, _ := json.Marshal(entry)
		if len(entries) >= 10 || used+len(size) > 12000 {
			out["worker_questions_next_offset"] = offset + len(entries)
			break
		}
		used += len(size)
		entries = append(entries, entry)
	}
	if len(entries) > 0 {
		if _, err := validateProjectDialogActionTarget(ctx, store, svc, pilot, projectDialogMainBinding(turn), taskID); err != nil {
			return errors.New("PROJECT_BINDING_CHANGED")
		}
		out["worker_questions"] = entries
	}
	return nil
}

func projectWorkerAskMatches(ask PendingAsk, row RunflowNode) bool {
	if ask.SessionKey == "" || ask.SessionKey != row.SessionKey || row.Status != RunflowNodeRunning && row.Status != RunflowNodePending {
		return false
	}
	if isWorkflowQuestionToolCallID(ask.ToolCallID) {
		return len(ask.Questions) == 1 && ask.ToolCallID == workflowQuestionToolCallID(row.ID, row.ExecutionGen, ask.Questions[0].Question)
	}
	return true
}
