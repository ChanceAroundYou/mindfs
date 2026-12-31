package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

func projectTaskEventBody(events []projectTaskEventPayloadEvent) string {
	var b strings.Builder
	b.WriteString("项目任务事件")
	for _, ev := range events {
		fmt.Fprintf(&b, "\n- task_id=%s reason=%s number=%d", ev.TaskID, ev.Reason, ev.Number)
		if ev.RunID != "" {
			fmt.Fprintf(&b, " run_id=%s", ev.RunID)
		}
		if ev.AskID != "" {
			fmt.Fprintf(&b, " ask_id=%s", ev.AskID)
		}
		if ev.EventID != "" {
			fmt.Fprintf(&b, " event_id=%s", ev.EventID)
		}
		if ev.NodeRunID != "" {
			fmt.Fprintf(&b, " node_run_id=%s", ev.NodeRunID)
		}
		if ev.Summary != "" {
			fmt.Fprintf(&b, " evidence=%s", ev.Summary)
		}
		if ev.Phase != "" {
			fmt.Fprintf(&b, " phase=%s attempt=%s at=%s", ev.Phase, ev.Attempt, ev.At)
		} else if ev.Attempt != "" {
			attempt := ev.Attempt
			if len(attempt) > 16 {
				attempt = attempt[:16]
			}
			fmt.Fprintf(&b, " attempt=%s", attempt)
		}
	}
	return b.String()
}

func projectTaskEventSkippedEvidence(messageID string) string {
	return "event:terminal-no-action:" + messageID
}

func projectEventRunMatches(ctx context.Context, q queryRower, taskID, runID string) (bool, error) {
	engine, err := taskEngineOf(ctx, q, taskID)
	return engine.Engine == EngineWorkflow && runID != "" && engine.RunflowID == runID, err
}

// projectTaskEventProjection preserves unrecognized and exceptional events. A missing
// task is not proof of completion, and a successful run on a pending task needs review.
func projectTaskEventProjection(ctx context.Context, q messageQueueExecer, root string, events []projectTaskEventPayloadEvent) ([]projectTaskEventPayloadEvent, error) {
	// Do not surface account-specific plan notifications in historical prompts.
	return projectTaskEventProjectionFor(ctx, q, root, "", events)
}

func projectTaskEventProjectionFor(ctx context.Context, q messageQueueExecer, root, actor string, events []projectTaskEventPayloadEvent) ([]projectTaskEventPayloadEvent, error) {
	out := make([]projectTaskEventPayloadEvent, 0, len(events))
	for _, ev := range events {
		if ev.ProjectGeneration != 0 {
			fact, err := projectTaskWakeFact(ctx, q, root, ev.TaskID, ev.RunID, ev.ProjectGeneration, actor, ev.Version, ev.Reason)
			if err != nil {
				return nil, err
			}
			if (fact.actor == "" || fact.actor == actor) && ev.ProjectGeneration == fact.generation && ev.Version != "" && fact.version == ev.Version && fact.reason == ev.Reason && fact.attempt == ev.Attempt {
				out = append(out, ev)
			}
			continue
		}
		switch ev.Reason {
		case "success", "review", "progress", "router_event:run_settled", "router_event:turn_settled", "router_event:worker_request",
			"router_event:step_observed", "router_event:scheduled_check", "router_event:turn_heartbeat":
		default:
			out = append(out, ev)
			continue
		}
		if ev.Reason == "router_event:scheduled_check" {
			current, err := projectEventRunMatches(ctx, q, ev.TaskID, ev.RunID)
			if err != nil {
				return nil, err
			}
			if !current {
				continue
			}
		}
		var status, archived string
		err := q.QueryRowContext(ctx, `SELECT status, archived_at FROM tasks WHERE root_id=? AND id=?`, root, ev.TaskID).Scan(&status, &archived)
		if errors.Is(err, sql.ErrNoRows) {
			out = append(out, ev)
			continue
		}
		if err != nil {
			return nil, err
		}
		if status != StatusSuccess && status != StatusCancelled && archived == "" || !ordinaryLateEvent(ctx, q, root, ev) {
			out = append(out, ev)
		}
	}
	return out, nil
}

// A turn may have failed, and a worker request may require an answer.
// Only classify these as routine from the original structured event.
func ordinaryLateEvent(ctx context.Context, q messageQueueExecer, root string, ev projectTaskEventPayloadEvent) bool {
	if ev.AskID != "" {
		return false
	}
	if ev.Reason != "router_event:turn_settled" && ev.Reason != "router_event:worker_request" {
		return true
	}
	if ev.EventID == "" {
		return false
	}
	var payload, activity string
	err := q.QueryRowContext(ctx, `SELECT payload_json,user_activity_id FROM router_events
 WHERE root_id=? AND task_id=? AND run_id=? AND id=? AND 'router_event:'||kind=?`, root, ev.TaskID, ev.RunID, ev.EventID, ev.Reason).Scan(&payload, &activity)
	if err != nil {
		return false
	}
	if ev.Reason == "router_event:turn_settled" {
		var turn struct {
			Failed *bool
			Error  string
		}
		return json.Unmarshal([]byte(payload), &turn) == nil && turn.Failed != nil && !*turn.Failed && turn.Error == ""
	}
	var request WorkerRequestPayload
	if json.Unmarshal([]byte(payload), &request) != nil || request.RequestedAction != "project_review_result" {
		return false
	}
	action, _ := request.Target["action_id"].(string)
	status, _ := request.Target["status"].(string)
	return action != "" && activity == "project-review:"+action && request.WorkerSessionKey == projectReviewSessionKey(action) && (status == "passed" || status == "failed" || status == "unknown")
}

func projectTaskEventBindingMatches(row projectInboxRow, msg ProjectDialogMessage, binding ProjectContext) error {
	if err := projectTaskEventReceiptMatches(row, msg); err != nil {
		return err
	}
	p, err := parseProjectTaskEventPayload(row.payloadJSON)
	if err != nil {
		return err
	}
	r := row.receipt
	hash, err := projectInboxRequestHash(ProjectInboxRequest{Scope: ProjectInboxScope{RootID: r.RootID, ProjectID: r.ProjectID, SessionKey: r.SessionKey, TaskID: r.TaskID}, Body: row.body, PayloadJSON: row.payloadJSON, BindingVersion: r.BindingVersion})
	if err != nil {
		return err
	}
	if hash != r.PayloadHash {
		return ErrProjectInboxTargetMismatch
	}
	if p.NodeID != binding.NodeID || p.RootInstance != binding.RootInstance || p.RootID != binding.RootID || p.ProjectID != binding.ProjectID || p.OwnerID != binding.OwnerID || p.ContextKey != binding.ContextKey || p.SessionKey != binding.SessionKey || p.Revision != binding.Revision || r.BindingVersion != binding.Revision || r.SessionKey != binding.SessionKey {
		return ErrProjectInboxTargetMismatch
	}
	return nil
}

// prepareLateProjectTaskEvent runs inside the context gate before any agent/config work.
func (rs *RouterService) prepareLateProjectTaskEvent(ctx context.Context, c ProjectContext, in *ProjectContextRunInput) (bool, error) {
	if in.dialog == nil {
		return false, nil
	}
	request, ok := projectTaskEventRequestID(*in.dialog)
	if !ok {
		return false, nil
	}
	msg, err := rs.service.loadCanonicalProjectDialogMessage(ctx, c, *in.dialog)
	if err != nil {
		return false, err
	}
	if in.TurnID != "dialog:"+msg.ID {
		return false, ErrProjectInboxTargetMismatch
	}
	store := rs.taskStore()
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	current, found, err := lookupProjectContext(ctx, tx, c.RootID, c.ProjectID, c.ContextKey)
	if err != nil {
		return false, err
	}
	if !found || current != c {
		return false, ErrProjectInboxTargetMismatch
	}
	row, err := loadProjectInboxRow(ctx, tx, request)
	if err != nil {
		return false, err
	}
	if err := projectTaskEventBindingMatches(row, msg, c); err != nil {
		return false, err
	}
	if row.receipt.State == ProjectInboxProcessed && row.receipt.ProcessEvidence == projectTaskEventSkippedEvidence(msg.ID) {
		return true, nil
	}
	if row.receipt.State == ProjectInboxRevoked {
		return false, fmt.Errorf("%w: %s", ErrProjectInboxRevoked, request)
	}
	if row.receipt.State != ProjectInboxReceived {
		return false, fmt.Errorf("%w: %s state=%s", ErrProjectDialogAlreadyConsumed, request, row.receipt.State)
	}
	payload, err := parseProjectTaskEventPayload(row.payloadJSON)
	if err != nil {
		return false, err
	}
	var events []projectTaskEventPayloadEvent
	if strings.HasPrefix(request, projectDeferredRequestPrefix) {
		valid, checkErr := checkDeferredEvent(ctx, tx, c, msg, request, payload.Events)
		if checkErr != nil {
			return false, checkErr
		}
		if valid {
			events = payload.Events
		}
	} else {
		events, err = projectTaskEventProjectionFor(ctx, tx, c.RootID, rs.service.ApprovalUser(), payload.Events)
	}
	if err != nil {
		return false, err
	}
	if len(events) == 0 {
		inbox := store.ProjectInbox().WithTx(tx)
		_, changed, err := inbox.Consume(ctx, ProjectInboxConsume{RequestID: request, TurnID: "dialog:" + msg.ID, Target: ProjectInboxTarget{RootID: c.RootID, ProjectID: c.ProjectID, SessionKey: c.SessionKey, BindingVersion: c.Revision}})
		if err != nil {
			return false, err
		}
		if !changed {
			return false, ErrProjectDialogAlreadyConsumed
		}
		if err = restoreFilteredIdleCursors(ctx, tx, request, payload.Events, nil); err != nil {
			return false, err
		}
		if _, _, err = inbox.ConfirmProcessed(ctx, ProjectInboxProcessRequest{RequestID: request, Evidence: projectTaskEventSkippedEvidence(msg.ID)}); err != nil {
			return false, err
		}
		if err := tx.Commit(); err != nil {
			return false, err
		}
		return true, nil
	}
	in.dialogEventBody = projectTaskEventBody(events)
	if in.ProjectAction != nil {
		allowed := map[string]bool{}
		for _, ev := range events {
			allowed[ev.TaskID] = true
		}
		for id := range in.ProjectAction.pilots {
			if !allowed[id] {
				delete(in.ProjectAction.pilots, id)
			}
		}
		in.ProjectAction.Pilot = nil
		for _, pilot := range in.ProjectAction.pilots {
			in.ProjectAction.Pilot = pilot
			break
		}
		if in.ProjectAction.Pilot == nil {
			in.ProjectAction = nil
		}
	}
	return false, nil
}

// Historical event bodies must not reintroduce entries filtered from a mixed batch.
func projectTaskEventPriorProjection(ctx context.Context, store *TaskStore, binding ProjectContext, prior []ProjectDialogMessage) ([]ProjectDialogMessage, error) {
	out := make([]ProjectDialogMessage, 0, len(prior))
	for _, msg := range prior {
		request, ok := projectTaskEventRequestID(msg)
		if !ok {
			out = append(out, msg)
			continue
		}
		row, err := loadProjectInboxRow(ctx, store.db, request)
		if err != nil {
			return nil, err
		}
		if projectTaskEventBindingMatches(row, msg, binding) != nil || row.receipt.ProcessEvidence == projectTaskEventSkippedEvidence(msg.ID) {
			continue
		}
		p, err := parseProjectTaskEventPayload(row.payloadJSON)
		if err != nil {
			return nil, err
		}
		events, err := projectTaskEventProjection(ctx, store.db, binding.RootID, p.Events)
		if err != nil {
			return nil, err
		}
		if len(events) == 0 {
			continue
		}
		msg.Body = projectTaskEventBody(events)
		out = append(out, msg)
	}
	return out, nil
}
