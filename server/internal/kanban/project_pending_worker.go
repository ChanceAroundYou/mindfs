package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
)

// Project pending has two distinct audiences. Keep approvals account-scoped.
// Workflow questions can have no account, so resolve them only for captured
// task grants and each task's current owner, run and worker session.
func projectPendingWorkerQuestions(ctx context.Context, turn *ProjectContextTurn, store *TaskStore, taskID, user string, offset int, out map[string]any) error {
	svc := turn.holder.service
	taskIDs := []string{}
	targets := turn.dialogTargets
	if len(targets) == 0 && turn.dialogPilot != nil {
		targets = map[string]*ProjectDialogActionPilot{turn.dialogPilot.TaskID: turn.dialogPilot}
	}
	// An event scoped to an unavailable task must never expand to the
	// remaining tasks registered on this root.
	if len(targets) == 0 {
		return nil
	}
	if taskID != "" {
		taskIDs = append(taskIDs, taskID)
	} else {
		for id := range targets {
			taskIDs = append(taskIDs, id)
		}
		sort.Strings(taskIDs)
	}
	entries := []map[string]any{}
	used, skip := 0, offset
	more := false
	for _, id := range taskIDs {
		captured := targets[id]
		pilot := svc.taskPilot(turn.RootID, id)
		if pilot == nil || pilot.ActorID != user || !projectPendingPilotMatches(captured, pilot) {
			continue
		}
		if _, err := validateProjectDialogActionTarget(ctx, store, svc, pilot, projectDialogMainBinding(turn), id); err != nil {
			continue
		}
		task, err := store.GetTask(ctx, id)
		if err != nil {
			return err
		}
		if task.ArchivedAt != "" || task.RootID != turn.RootID || isTerminalStatus(task.Status) {
			continue
		}
		run, current, err := svc.runflowForTask(ctx, store, id)
		if err != nil {
			return err
		}
		if !current || run == nil || run.TaskID != id {
			continue
		}
		asks, err := NewPendingAskStore(store.db).ListPendingAsks(ctx, PendingAskFilter{RootID: turn.RootID, TaskID: id, RunflowID: run.ID, Source: PendingAskSourceNode, Kind: PendingAskKindQuestion, Status: PendingAskStatusPending, OpenOnly: true})
		if err != nil {
			return err
		}
		if len(asks) == 0 {
			continue
		}
		rows, err := store.ListRunflowNodes(ctx, run.ID)
		if err != nil {
			return err
		}
		latest := workflowLatestTopLevelRunflowNodes(rows)
		for _, ask := range asks {
			row, ok := latest[ask.NodeID]
			if ask.UserID != "" && ask.UserID != user || !ok || !projectWorkerAskMatches(ask, row) {
				continue
			}
			if skip > 0 {
				skip--
				continue
			}
			entry := map[string]any{"ask_id": ask.ID, "node_id": ask.NodeID, "node_run_id": row.ID, "run_id": run.ID, "revision": run.Revision, "task_id": id}
			if projectWorkerQuestionRequiresUser(ask) {
				entry["requires_user"] = true
			} else {
				entry["questions"] = ask.Questions
			}
			size, _ := json.Marshal(entry)
			if len(entries) >= 10 || used+len(size) > 12000 {
				more = true
				break
			}
			used += len(size)
			entries = append(entries, entry)
		}
		if more {
			break
		}
	}
	if len(entries) > 0 {
		for _, entry := range entries {
			id, _ := entry["task_id"].(string)
			captured := targets[id]
			pilot := svc.taskPilot(turn.RootID, id)
			if !projectPendingPilotMatches(captured, pilot) {
				return errors.New("PROJECT_BINDING_CHANGED")
			}
			if _, err := validateProjectDialogActionTarget(ctx, store, svc, pilot, projectDialogMainBinding(turn), id); err != nil {
				return errors.New("PROJECT_BINDING_CHANGED")
			}
		}
		out["worker_questions"] = entries
	}
	if more {
		out["worker_questions_next_offset"] = offset + len(entries)
	}
	return nil
}

func projectPendingPilotMatches(captured, current *ProjectDialogActionPilot) bool {
	return captured != nil && current != nil && *captured == *current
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

// Keep the observation and answer paths in agreement. A hidden question
// cannot be answered from a guessed option or a historical event.
func projectWorkerQuestionRequiresUser(ask PendingAsk) bool {
	data, err := json.Marshal(ask.Questions)
	if err != nil || len(data) > 10000 || len(ask.Questions) == 0 {
		return true
	}
	_, redacted := redactRouterReadContent(string(data))
	return redacted
}
