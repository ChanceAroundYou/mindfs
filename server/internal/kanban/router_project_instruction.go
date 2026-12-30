package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
)

// projectInstructionEligible is only an admission hint; forwarding rechecks the
// binding, generation and registration before claiming any effect.
func (rs *RouterService) projectInstructionEligible(ctx context.Context, task Task) bool {
	store := rs.taskStore()
	if store == nil {
		return false
	}
	state, err := store.ProjectCutover().ResolveTask(ctx, task.RootID, task.ID)
	if err != nil {
		return false
	}
	if state.Phase != ProjectCutoverPhaseActive || state.Owner != ProjectCutoverSideProject {
		// Existing claims must be allowed to settle during a freeze. Each
		// message is independently checked again before any new claim.
		var count int
		err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_task_cutover_claims WHERE root_id=? AND task_id=? AND side=? AND effect_id LIKE 'task-instruction:%'`, task.RootID, task.ID, ProjectCutoverSideProject).Scan(&count)
		return err == nil && count > 0
	}
	main, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
	if err != nil {
		return false
	}
	status := rs.service.taskPilotStatus(ctx, main, task.ID)
	return status.Eligible && status.TaskID == task.ID && status.CutoverGeneration == state.Generation
}

// forwardProjectInstruction keeps the original queue row until the project
// dialog has processed it. A cutover claim makes rollback wait for that receipt.
func (rs *RouterService) forwardProjectInstruction(ctx context.Context, taskID string, trigger RouterTrigger) error {
	store := rs.taskStore()
	if store == nil {
		return errors.New("task store unavailable")
	}
	var ids []string
	if trigger.UserMessage != nil {
		ids = append(ids, trigger.UserMessage.recoveredIDs...)
		ids = append(ids, trigger.UserMessage.ID)
	} else if trigger.UserActivityID != "" {
		msg, err := store.MessageQueue().FetchByIdempotencyKey(ctx, taskID, "comment:"+trigger.UserActivityID)
		if err != nil {
			return err
		}
		ids = append(ids, msg.ID)
	} else {
		return errors.New("instruction has no durable queue reference")
	}
	for _, id := range ids {
		msg, err := store.MessageQueue().GetMessage(ctx, id)
		if errors.Is(err, ErrMessageNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if msg.TaskID != taskID || msg.RootID != rs.rootID || msg.TargetKind != MessageTargetRouter {
			return ErrCommentConflict
		}
		if err := rs.forwardOneProjectInstruction(ctx, store, msg); err != nil {
			return err
		}
	}
	return nil
}

func (rs *RouterService) forwardOneProjectInstruction(ctx context.Context, store *TaskStore, msg QueuedMessage) error {
	payload, err := decodeTaskMessagePayload(msg.PayloadJSON)
	if err != nil {
		return err
	}
	if payload.WasDeferred && msg.ID != "project-initial-"+msg.TaskID {
		if err := validateDeferredProjectSelection(ctx, store, msg, payload); err != nil {
			return err
		}
	}
	origin := strings.TrimSpace(payload.Origin)
	if origin != "" && origin != ProjectDialogOriginUser && origin != "worker" {
		return errors.New("non-user task message awaits event routing")
	}
	effect := "task-instruction:" + msg.ID
	if err := ensureProjectCutoverSchema(ctx, store.db); err != nil {
		return err
	}
	claim, found, err := loadCutoverClaimTx(ctx, store.db, msg.RootID, msg.TaskID, effect)
	if err != nil {
		return err
	}
	// A progress report is an event addressed to the project. Only legacy
	// reports with an existing claim still need the old settlement handshake.
	if origin == "worker" && !found {
		main, ok := rs.service.ProjectContact(ctx, msg.RootID)
		if !ok {
			return errors.New("worker report awaits project inbox")
		}
		if err := rs.postWorkerReport(ctx, main, msg, effect); err != nil {
			return err
		}
		receipt, err := store.ProjectInbox().GetReceipt(ctx, effect)
		if err != nil || receipt.State != ProjectInboxProcessed {
			return err
		}
		_, err = store.MessageQueue().ConfirmConsumed(ctx, msg.ID, MessageTarget{TaskID: msg.TaskID, Kind: MessageTargetRouter})
		return err
	}
	state, err := store.ProjectCutover().ResolveTask(ctx, msg.RootID, msg.TaskID)
	if err != nil {
		return err
	}
	if !found {
		task, err := store.GetTask(ctx, msg.TaskID)
		if err != nil {
			return err
		}
		if task.ArchivedAt != "" {
			return ErrTaskClosed
		}
		if err := routeTaskStatusError(task.Status); err != nil {
			return err
		}
		if state.Phase != ProjectCutoverPhaseActive || state.Owner != ProjectCutoverSideProject {
			return errors.New("instruction awaits project ownership")
		}
		main, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
		if err != nil {
			return err
		}
		status := rs.service.taskPilotStatus(ctx, main, msg.TaskID)
		if !status.Eligible || status.TaskID != msg.TaskID || status.CutoverGeneration != state.Generation {
			return errors.New("instruction awaits eligible project task registration")
		}
		claim, err = store.ProjectCutover().ClaimExecution(ctx, ProjectCutoverClaimRequest{RootID: msg.RootID, TaskID: msg.TaskID, Binding: state.Binding, ExpectedGeneration: state.Generation, Side: ProjectCutoverSideProject, EffectID: effect})
		if err != nil {
			return err
		}
	}
	if claim.Side != ProjectCutoverSideProject {
		return errors.New("instruction claim side mismatch")
	}
	main, err := store.ProjectCutover().ResolveMain(ctx, state.Binding)
	if err != nil {
		return err
	}
	var requestID string
	if origin == "worker" {
		err = rs.postWorkerReport(ctx, main, msg, effect)
		requestID = effect
	} else {
		var dialog ProjectDialogMessage
		dialog, _, err = rs.service.PostProjectDialogMessage(ctx, ProjectDialogMessageInput{
			RootID: msg.RootID, Ref: main.Ref, ContextKey: main.ContextKey, OwnerID: main.OwnerID,
			ClientMessageID: effect, Origin: ProjectDialogOriginUser, Source: "task:" + msg.TaskID,
			Timeline: "task-instruction", Body: msg.Body, Attachments: payload.Attachments,
		})
		requestID = projectDialogInboxRequestID(dialog.ID)
	}
	if err != nil {
		return err
	}
	receipt, err := store.ProjectInbox().GetReceipt(ctx, requestID)
	if err != nil {
		return err
	}
	if receipt.State != ProjectInboxProcessed {
		return errors.New("instruction awaits project receipt")
	}
	if claim.State != ProjectCutoverClaimResolved {
		raw, _ := json.Marshal(projectInstructionReceipt{
			RequestID: receipt.RequestID, State: string(receipt.State),
			WorkflowChoice: payload.WorkflowChoice, WorkflowVersionID: payload.WorkflowVersionID,
		})
		claim, err = store.ProjectCutover().SettleExecution(ctx, ProjectCutoverSettleRequest{RootID: msg.RootID, TaskID: msg.TaskID, EffectID: effect, Side: ProjectCutoverSideProject, Outcome: ProjectCutoverOutcomeResolved, EvidenceJSON: string(raw)})
		if err != nil {
			return err
		}
	}
	var evidence projectInstructionReceipt
	if claim.State != ProjectCutoverClaimResolved || json.Unmarshal([]byte(claim.EvidenceJSON), &evidence) != nil || evidence.RequestID != receipt.RequestID || evidence.State != string(ProjectInboxProcessed) {
		return fmt.Errorf("instruction claim has invalid receipt evidence")
	}
	_, err = store.MessageQueue().ConfirmConsumed(ctx, msg.ID, MessageTarget{TaskID: msg.TaskID, Kind: MessageTargetRouter})
	return err
}

func (rs *RouterService) routeProjectInstruction(taskID string, trigger RouterTrigger) {
	ctx := context.Background()
	if err := rs.forwardProjectInstruction(ctx, taskID, trigger); err != nil {
		if errors.Is(err, ErrTaskClosed) {
			activity, lookupErr := rs.service.ActivityServiceForRoot(rs.rootID)
			if lookupErr == nil {
				lookupErr = activity.failUnusedRoutePlaceholder(ctx, &RouterDecision{TaskID: taskID, PlaceholderActivityID: trigger.PlaceholderID}, err.Error())
			}
			if lookupErr != nil {
				log.Printf("[router] task instruction placeholder update failed task=%s", taskID)
			}
			return
		}
		// The durable queue remains pending for the periodic recovery scanner.
		logProjectInstructionHold(taskID, err)
	}
}

func logProjectInstructionHold(taskID string, err error) {
	log.Printf("[router] task instruction pending project delivery task=%s", taskID)
}

func (rs *RouterService) postWorkerReport(ctx context.Context, main ProjectContext, msg QueuedMessage, effect string) error {
	summary, _ := redactRouterReadContent(strings.TrimSpace(msg.Body))
	runes := []rune(summary)
	if len(runes) > 500 {
		summary = string(runes[:500]) + "…"
	}
	_, _, err := rs.service.PostProjectTaskEvent(ctx, main, TaskWakeBatch{RootID: msg.RootID, RequestID: effect, Events: []TaskWakeEvent{{RootID: msg.RootID, TaskID: msg.TaskID, Reason: "worker_message", EventID: msg.ID, Summary: summary}}})
	return err
}
