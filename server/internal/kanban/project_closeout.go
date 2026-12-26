package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Closeout is available only to the explicitly handed-over task. Startup
// remains on the separate approval-gated project action path.
type projectCloseoutArgs struct {
	ActionSeq *int                  `json:"action_seq"`
	TaskID    string                `json:"task_id"`
	RunID     string                `json:"run_id"`
	Items     []AcceptanceItemInput `json:"items,omitempty"`
	Summary   string                `json:"summary,omitempty"`
}

func attachProjectCloseoutTools(in *ProjectContextRunInput, turn *ProjectContextTurn, store *TaskStore, pilot *ProjectDialogActionPilot) error {
	for _, kind := range []string{"record_acceptance", "complete_task", "archive_task"} {
		name := "project_" + kind
		for _, existing := range in.Tools {
			if existing.Name == name {
				return fmt.Errorf("project closeout: duplicate tool %s", name)
			}
		}
		properties := map[string]any{
			"action_seq": map[string]any{"type": "integer", "minimum": 0},
			"task_id":    map[string]any{"type": "string"},
			"run_id":     map[string]any{"type": "string", "description": "任务当前 Run 的精确 ID"},
		}
		required := []string{"action_seq", "task_id", "run_id"}
		if kind == "record_acceptance" {
			properties["items"] = map[string]any{"type": "array", "items": objectSchema(map[string]any{
				"node_id": map[string]any{"type": "string"}, "text": map[string]any{"type": "string"},
				"evidence_class": map[string]any{"type": "string", "enum": []string{"artifact"}},
				"evidence_ref":   map[string]any{"type": "string"},
			}, []string{"text", "evidence_class"})}
			required = append(required, "items")
		}
		if kind == "complete_task" {
			properties["summary"] = map[string]any{"type": "string"}
			required = append(required, "summary")
		}
		in.Tools = append(in.Tools, RouterToolSpec{Name: name, Description: "对已移交的指定任务和当前 Run 执行" + kind + "；验收与完成必须有可核验的证据，归档只允许终态。", Object: RouterToolTask, Action: kind, Class: RouterToolWrite, Mutability: RouterToolMutable, InputSchema: objectSchema(properties, required), Handler: func(ctx context.Context, raw json.RawMessage) (string, error) {
			return executeProjectCloseout(ctx, turn, store, pilot, kind, raw)
		}})
	}
	return nil
}

func executeProjectCloseout(ctx context.Context, turn *ProjectContextTurn, store *TaskStore, pilot *ProjectDialogActionPilot, kind string, raw json.RawMessage) (string, error) {
	bound, ok := ProjectContextTurnFromContext(ctx)
	if !ok || bound != turn || turn == nil {
		return "", errors.New("project closeout: tool invoked outside bound turn")
	}
	var args projectCloseoutArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", err
	}
	if args.ActionSeq == nil || *args.ActionSeq < 0 || strings.TrimSpace(args.TaskID) == "" || strings.TrimSpace(args.RunID) == "" {
		return "", errors.New("project closeout: action_seq, task_id and run_id required")
	}
	turn.actionMu.Lock()
	defer turn.actionMu.Unlock()
	if err := turn.ValidateToolCall(ctx, "project_"+kind); err != nil {
		return "", err
	}
	if err := verifyProjectTurnBinding(ctx, store, turn); err != nil {
		return "", err
	}
	svc := turn.holder.service
	state, err := validateProjectDialogActionTarget(ctx, store, svc, pilot, projectDialogMainBinding(turn), args.TaskID)
	if err != nil {
		return "", err
	}
	if err := verifyStoredProjectBinding(ctx, store, turn.Ref, turn.OwnerID, args.TaskID); err != nil {
		return "", err
	}
	task, err := store.GetTask(ctx, args.TaskID)
	if err != nil {
		return "", err
	}
	if task.RootID != turn.RootID {
		return "", errors.New("project closeout: wrong root")
	}
	run, err := store.RunflowForTask(ctx, task.ID)
	if err != nil {
		return "", err
	}
	if run == nil || run.ID != args.RunID || run.TaskID != task.ID {
		return "", errors.New("project closeout: run is not current for task")
	}
	switch kind {
	case "record_acceptance":
		if isTerminalStatus(task.Status) {
			return "", errors.New("project closeout: task is terminal")
		}
		args.Items, err = normalizeAcceptanceItems(args.Items)
		if err != nil {
			return "", err
		}
		for _, item := range args.Items {
			if item.EvidenceClass != AcceptanceArtifact {
				return "", errors.New("project closeout: a verifiable artifact is required")
			}
		}
	case "complete_task":
		if strings.TrimSpace(args.Summary) == "" {
			return "", errors.New("project closeout: summary required")
		}
		if isTerminalStatus(task.Status) && task.Status != StatusSuccess {
			return "", errors.New("project closeout: task is terminal without completion")
		}
		if isTerminalStatus(task.Status) {
			completion, exists, err := store.GetTaskCompletion(ctx, task.ID)
			if err != nil {
				return "", err
			}
			if !exists || completion.Status != CompletionStatusCompleted || completion.RunID != run.ID {
				return "", errors.New("project closeout: completed task lacks current run evidence")
			}
		}

		if !isTerminalStatus(task.Status) {
			items, err := store.ListAcceptanceItems(ctx, task.ID, run.ID)
			if err != nil {
				return "", err
			}
			if len(items) == 0 {
				return "", errors.New("project closeout: acceptance evidence required")
			}
			report, err := svc.EvaluateCompletion(ctx, store, task, run)
			if err != nil {
				return "", err
			}
			if !report.Passed {
				data, _ := json.Marshal(report)
				return "", fmt.Errorf("project closeout: evidence gate not passed: %s", data)
			}
		}
	case "archive_task":
		if !isTerminalStatus(task.Status) {
			return "", ErrTaskNotArchivable
		}
	default:
		return "", errors.New("project closeout: unknown action")
	}
	payload, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	id := turn.TurnID + ":closeout:" + strconv.Itoa(*args.ActionSeq)
	requestID := id + ":decision"
	old, found, err := loadProjectDecisionByRequest(ctx, store.db, requestID)
	if err != nil {
		return "", err
	}
	if found {
		if old.ProjectID != turn.ProjectID || old.DecisionID != id || old.Kind != "project_"+kind || old.PayloadJSON != string(payload) {
			return "", ErrProjectActionSubmitConflict
		}
	} else {
		if _, err := turn.holder.CommitProjectContextAction(ctx, turn, ProjectContextAction{DecisionID: id, RequestID: requestID, Kind: "project_" + kind, PayloadJSON: string(payload)}); err != nil {
			return "", err
		}
	}
	claim, effectID, err := claimCutoverExecution(ctx, store, state, ProjectCutoverSideProject, id, *args.ActionSeq)
	if err != nil {
		return "", err
	}
	if claim.Replayed {
		if claim.State != ProjectCutoverClaimResolved || claim.RunID != run.ID || claim.EvidenceJSON != string(payload) {
			return "", errors.New("project closeout: previous effect is unresolved or conflicts")
		}
		return `{"ok":true}`, nil
	}
	// A claim fences cutover until the effect is durably accounted for. A lost
	// receipt remains unknown rather than applying the operation twice.
	switch kind {
	case "record_acceptance":
		_, err = store.ReplaceAcceptanceItems(ctx, task.ID, run.ID, args.Items)
	case "complete_task":
		err = svc.applyCompleteTask(ctx, store, task, RouterDecision{ID: id, TaskID: task.ID, RootID: task.RootID}, RouterAction{Kind: RouterActionComplete, RunID: run.ID, Summary: args.Summary})
	case "archive_task":
		_, err = svc.ArchiveTask(ctx, ArchiveTaskInput{RootID: task.RootID, TaskID: task.ID, Archived: true})
	}
	if err != nil {
		return "", settleCutoverUnknownWithError(ctx, store, state, effectID, ProjectCutoverSideProject, err)
	}
	if err := settleCutoverExecution(ctx, store, state, effectID, ProjectCutoverSideProject, ProjectCutoverOutcomeResolved, string(payload), run.ID); err != nil {
		return "", err
	}
	return `{"ok":true}`, nil
}
