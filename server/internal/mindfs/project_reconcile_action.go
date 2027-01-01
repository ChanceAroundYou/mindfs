package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
)

// Reuse the recovery path for a single approved action. This operation never
// creates a proposal, claims a worker, or replays the original control.
func reconcileProjectAction(ctx context.Context, turn *ProjectContextTurn, store *TaskStore, pilot *ProjectDialogActionPilot, target ProjectCutoverState, args projectCloseoutArgs) (string, error) {
	id := args.Management.ApprovalID
	want := projectCloseoutArgs{TaskID: args.TaskID, ActionSeq: args.ActionSeq, Management: &projectManagement{Op: "reconcile_action", ApprovalID: id}}
	if !projectHintID(id) || !reflect.DeepEqual(args, want) {
		return "", ErrProjectActionSubmitInvalid
	}
	svc := turn.holder.service
	if !durableDispositionTarget(pilot) || !turn.LiveProjectOwner(ctx) || pilot.ActorID != svc.ApprovalUser() {
		return "", ErrProjectActionNotAuthorized
	}
	asks := NewPendingAskStore(store.db)
	a, err := asks.GetPendingAsk(ctx, id)
	if err != nil || a.RootID != turn.RootID || a.TaskID != args.TaskID || a.UserID != pilot.ActorID || (a.ActionKind != "project.control_node" && a.ActionKind != "project.control_run" && a.ActionKind != "project.request_repair") {
		return "", ErrProjectActionNotAuthorized
	}
	if a.Status == PendingAskStatusExecutionUnknown {
		err = svc.reconcileProjectCloseout(ctx, a, pilot.ActorID, &target)
		if err != nil && !errors.Is(err, ErrProjectActionSubmitUnknown) && !errors.Is(err, ErrPendingAskNotOpen) {
			return "", err
		}
		a, err = asks.GetPendingAsk(ctx, id)
		if err != nil {
			return "", err
		}
	}
	out := map[string]any{"approval_id": id, "task_id": a.TaskID, "status": a.Status, "processed": a.Status == PendingAskStatusExecuted, "started": false}
	switch a.Status {
	case PendingAskStatusExecutionUnknown:
		out["next_step"] = "No conclusive receipt. Do not replay. Inspect the original node events and disposition."
	case PendingAskStatusExecuted:
		out["next_step"] = "Original request processed. Verify worker progress separately."
	case PendingAskStatusFailed:
		out["next_step"] = "Inspect the original failure and current task before taking further action."
	default:
		return "", ErrPendingAskNotOpen
	}
	data, err := json.Marshal(out)
	return string(data), err
}

type projectReconcileItem struct {
	Task       string `json:"task"`
	ApprovalID string `json:"approval_id"`
}

// Each item takes the same turn lock and validates the original receipt
// exactly as a single reconciliation. Never submit the original effect.
func reconcileProjectBatch(ctx context.Context, turn *ProjectContextTurn, store *TaskStore, pilot *ProjectDialogActionPilot, args projectCloseoutArgs) (string, error) {
	items := args.Management.Actions
	if len(items) < 1 || len(items) > 10 || !reflect.DeepEqual(args, projectCloseoutArgs{Management: &projectManagement{Op: "reconcile_actions", Actions: items}}) {
		return "", ErrProjectActionSubmitInvalid
	}
	if !turn.LiveProjectOwner(ctx) {
		return "", ErrProjectActionNotAuthorized
	}
	out := make([]map[string]any, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		row := map[string]any{"task": item.Task, "approval_id": item.ApprovalID, "started": false}
		out = append(out, row)
		if item.Task == "" || !projectHintID(item.ApprovalID) {
			row["state"] = "invalid"
			continue
		}
		if seen[item.ApprovalID] {
			row["state"] = "duplicate"
			continue
		}
		seen[item.ApprovalID] = true
		raw, err := json.Marshal(projectCloseoutArgs{Task: item.Task, Management: &projectManagement{Op: "reconcile_action", ApprovalID: item.ApprovalID}})
		if err != nil {
			return "", err
		}
		reply, err := executeProjectCloseout(ctx, turn, store, pilot, "manage", raw)
		switch {
		case errors.Is(err, ErrProjectActionNotAuthorized), errors.Is(err, ErrProjectDialogActionNotPiloted):
			row["state"] = "denied"
		case err != nil || !json.Valid([]byte(reply)):
			row["state"] = "unavailable"
		default:
			row["state"] = "receipt"
			row["result"] = json.RawMessage(reply)
		}
	}
	return marshalRouterToolJSON(map[string]any{"items": out})
}

type projectBatchDecisionKey struct{}

type projectBatchExecution struct {
	decision  string
	turn      *ProjectContextTurn
	submitted bool
}

type projectBatchWrite struct {
	RequestID string `json:"request_id"`
	Task      string `json:"task"`
	Op        string `json:"op"`
	RunID     string `json:"run_id,omitempty"`
	Summary   string `json:"summary,omitempty"`
}

// Batch receipts are claimed before entering the ordinary single-item path.
// A crash or an ambiguous error leaves the claim unknown and never resubmits.
func executeProjectBatchWrites(ctx context.Context, turn *ProjectContextTurn, store *TaskStore, pilot *ProjectDialogActionPilot, args projectCloseoutArgs) (string, error) {
	items := args.Management.Writes
	if len(items) < 1 || len(items) > 10 || !reflect.DeepEqual(args, projectCloseoutArgs{Management: &projectManagement{Op: "batch_write", Writes: items}}) {
		return "", ErrProjectActionSubmitInvalid
	}
	if !turn.LiveProjectOwner(ctx) {
		return "", ErrProjectActionNotAuthorized
	}
	out := make([]map[string]any, 0, len(items))
	type completion struct {
		request    string
		processed  bool
		unresolved bool
	}
	completeState := map[string]completion{}
	var previousTask, previousRequest string
	for _, item := range items {
		if previousTask != "" {
			previous := out[len(out)-1]
			var result struct {
				State string `json:"state"`
			}
			if raw, ok := previous["result"].(json.RawMessage); ok {
				_ = json.Unmarshal(raw, &result)
			}
			prior := completeState[previousTask]
			if previous["state"] == "receipt" && (result.State == "processed" || result.State == "failed") {
				completeState[previousTask] = completion{request: previousRequest, processed: result.State == "processed"}
			} else if !prior.unresolved {
				state := previous["state"]
				completeState[previousTask] = completion{request: previousRequest, unresolved: state != "invalid" && state != "denied"}
			}
			previousTask = ""
		}
		if item.Op == "complete_task" {
			if id, err := resolveProjectSelector(ctx, store, turn, strings.TrimSpace(item.Task)); err == nil {
				prior := completeState[id]
				if !prior.unresolved || prior.request == item.RequestID {
					previousTask, previousRequest = id, item.RequestID
				}
			}
		}
		row := map[string]any{"request_id": item.RequestID, "task": item.Task, "op": item.Op, "started": false}
		out = append(out, row)
		if !projectHintID(item.RequestID) || item.Task == "" || (item.Op != "complete_task" && item.Op != "archive_task") || (item.Op == "complete_task" && strings.TrimSpace(item.Summary) == "") || (item.Op == "archive_task" && item.Summary != "") {
			row["state"] = "invalid"
			continue
		}
		taskID, actor, err := authorizeBatchWrite(ctx, turn, store, pilot, item)
		if err != nil {
			if errors.Is(err, ErrProjectContextAuthVersionStale) {
				row["state"] = "deferred"
				row["next_step"] = "Authorization advanced; retry this unstarted item with the same request_id in a new turn."
			} else if state, receipt := archivedBatchReceipt(ctx, turn, store, item); state != "" {
				row["state"] = state
				if receipt != "" {
					row["result"] = json.RawMessage(receipt)
				}
			} else {
				row["state"] = "denied"
			}
			continue
		}
		if item.Op == "complete_task" {
			if prior := completeState[taskID]; prior.unresolved && prior.request != item.RequestID {
				row["state"] = "blocked"
				row["next_step"] = "Inspect the unresolved completion using its original request_id."
				continue
			}
		}
		if item.Op == "archive_task" {
			if prior, seen := completeState[taskID]; seen && !prior.processed {
				row["state"] = "blocked"
				row["next_step"] = "The preceding completion is not processed; inspect its original receipt before archiving."
				continue
			}
		}
		selector := item.Task
		item.Task = taskID
		payload, err := json.Marshal(struct {
			Actor    string            `json:"actor"`
			Selector string            `json:"selector"`
			Item     projectBatchWrite `json:"item"`
		}{actor, selector, item})
		if err != nil {
			return "", err
		}
		ref := turn.Ref
		id := "batch-write:" + projectPayloadHash(ref.ProjectID+"\x00"+ref.RootInstance+"\x00"+item.RequestID)
		hash := projectPayloadHash(string(payload))
		seq := 0
		decision := "batch:" + projectPayloadHash(ref.ProjectID+"\x00"+ref.RootInstance+"\x00"+item.RequestID)
		action := (projectCloseoutProposal{Ref: ref, Args: projectCloseoutArgs{TaskID: taskID, ActionSeq: &seq}, Decision: decision}).actionID()
		unknownBytes, _ := json.Marshal(map[string]any{"state": "execution_unknown", "started": false, "action_id": action, "next_step": "Inspect the original action and receipt; do not replay."})
		unknown := string(unknownBytes)
		res, err := store.db.ExecContext(ctx, `INSERT INTO project_target_receipts
 (request_id,project_id,node_id,root_id,root_instance,revision,kind,payload_hash,payload_json,receipt_json,applied_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(request_id) DO NOTHING`, id, ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, "project_batch_write", hash, string(payload), unknown, formatProjectTime(store.now()))
		if err != nil {
			row["state"] = "unavailable"
			continue
		}
		n, err := res.RowsAffected()
		if err != nil {
			row["state"] = "unavailable"
			continue
		}
		if n == 0 {
			var savedHash, receipt string
			err = store.db.QueryRowContext(ctx, `SELECT payload_hash,receipt_json FROM project_target_receipts WHERE request_id=? AND project_id=? AND node_id=? AND root_id=? AND root_instance=? AND revision=? AND kind=?`, id, ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, "project_batch_write").Scan(&savedHash, &receipt)
			if err != nil || savedHash != hash {
				row["state"] = "conflict"
				continue
			}
			row["state"] = "receipt"
			row["result"] = json.RawMessage(batchCurrentReceipt(ctx, store, action, actor, taskID, receipt))
			continue
		}
		raw, _ := json.Marshal(projectCloseoutArgs{TaskID: taskID, RunID: item.RunID, Summary: item.Summary, ActionSeq: &seq})
		execution := &projectBatchExecution{decision: decision, turn: turn}
		reply, err := executeProjectCloseout(context.WithValue(ctx, projectBatchDecisionKey{}, execution), turn, store, pilot, item.Op, raw)
		if err != nil && !execution.submitted && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			reason := "preflight_rejected"
			if errors.Is(err, ErrTaskNotArchivable) {
				reason = "task_not_archivable"
			}
			data, _ := json.Marshal(map[string]any{"state": "failed", "started": false, "reason": reason, "next_step": "Inspect the current task and evidence before a new request."})
			reply, err = string(data), nil
		}
		if err != nil || !json.Valid([]byte(reply)) {
			row["state"] = "receipt"
			row["result"] = json.RawMessage(unknown)
			continue
		}
		res, err = store.db.ExecContext(ctx, `UPDATE project_target_receipts SET receipt_json=? WHERE request_id=? AND payload_hash=? AND receipt_json=?`, reply, id, hash, unknown)
		if err != nil {
			row["state"] = "receipt"
			row["result"] = json.RawMessage(unknown)
			continue
		}
		if n, _ = res.RowsAffected(); n != 1 {
			row["state"] = "receipt"
			row["result"] = json.RawMessage(unknown)
			continue
		}
		row["state"] = "receipt"
		row["result"] = json.RawMessage(reply)
	}
	return marshalRouterToolJSON(map[string]any{"items": out})
}

// Revalidate the current target even when returning an existing receipt.
func authorizeBatchWrite(ctx context.Context, turn *ProjectContextTurn, store *TaskStore, pilot *ProjectDialogActionPilot, item projectBatchWrite) (string, string, error) {
	turn.actionMu.Lock()
	defer turn.actionMu.Unlock()
	if err := turn.ValidateToolCall(ctx, "project_"+item.Op); err != nil {
		return "", "", err
	}
	version, err := NewProjectOwnership(store, turn.Ref.NodeID, nil).ProjectDecisionVersion(ctx, turn.ProjectID)
	if err != nil {
		return "", "", err
	}
	if version != turn.AuthorizationVersion() {
		return "", "", ErrProjectContextAuthVersionStale
	}
	if err := verifyProjectTurnBindingForReplay(ctx, store, turn, false); err != nil {
		return "", "", err
	}
	a := projectCloseoutArgs{Task: item.Task}
	if err := prepareCloseoutSelector(ctx, store, turn, item.Op, &a); err != nil {
		return "", "", err
	}
	if turn.dialogTargets != nil || turn.liveProjectTargets {
		pilot = turn.projectTarget(ctx, a.TaskID)
	}
	if pilot == nil {
		return "", "", ErrProjectActionNotAuthorized
	}
	if _, err := validateProjectDialogActionTarget(ctx, store, turn.holder.service, pilot, projectDialogMainBinding(turn), a.TaskID); err != nil {
		return "", "", err
	}
	if err := verifyStoredProjectBinding(ctx, store, turn.Ref, turn.OwnerID, a.TaskID); err != nil {
		return "", "", err
	}
	if !turn.hasApprovalFor(ctx, pilot) {
		return "", "", ErrProjectActionNotAuthorized
	}
	return a.TaskID, pilot.ActorID, nil
}

// Read the underlying approval state without submitting the action again.
func batchCurrentReceipt(ctx context.Context, store *TaskStore, action, actor, task, fallback string) string {
	a, err := NewPendingAskStore(store.db).GetPendingAskByDecisionID(ctx, ProjectActionIntentRequestID(action))
	if err != nil || a.UserID != actor || a.TaskID != task || a.ActionPayload["action_id"] != action {
		return fallback
	}
	state := string(a.Status)
	if a.Status == PendingAskStatusPending {
		state = "approval_requested"
	}
	var run string
	if a.Status == PendingAskStatusExecuted {
		snap, err := loadProjectActionSnapshot(ctx, store, a.DecisionID)
		var saved projectCloseoutProposal
		if err != nil || json.Unmarshal([]byte(snap.Payload), &saved) != nil || saved.Args.TaskID != task ||
			saved.Args.ActionSeq == nil || saved.actionID() != action || "project."+saved.Kind != a.ActionKind {
			return fallback
		}
		state, run = "processed", saved.Args.RunID
	}
	reply, err := closeoutResponse(&projectApprovalRequested{ApprovalID: a.ID, ActionID: action, TaskID: task}, state, a.Status == PendingAskStatusExecuted, run)
	if err != nil {
		return fallback
	}
	return reply
}

// Archived tasks cannot accept writes. An existing receipt remains readable to
// the current owner only while the original task binding and grant still match.
func archivedBatchReceipt(ctx context.Context, turn *ProjectContextTurn, store *TaskStore, item projectBatchWrite) (string, string) {
	if turn.ValidateToolCall(ctx, "project_"+item.Op) != nil || verifyProjectTurnBindingForReplay(ctx, store, turn, false) != nil {
		return "", ""
	}
	ref := turn.Ref
	id := "batch-write:" + projectPayloadHash(ref.ProjectID+"\x00"+ref.RootInstance+"\x00"+item.RequestID)
	var payload, receipt string
	err := store.db.QueryRowContext(ctx, `SELECT payload_json,receipt_json FROM project_target_receipts WHERE request_id=? AND project_id=? AND node_id=? AND root_id=? AND root_instance=? AND revision=? AND kind=?`, id, ref.ProjectID, ref.NodeID, ref.RootID, ref.RootInstance, ref.Revision, "project_batch_write").Scan(&payload, &receipt)
	if err != nil {
		return "", ""
	}
	var saved struct {
		Actor    string            `json:"actor"`
		Selector string            `json:"selector"`
		Item     projectBatchWrite `json:"item"`
	}
	if json.Unmarshal([]byte(payload), &saved) != nil || saved.Selector != item.Task {
		return "", ""
	}
	task, err := store.GetTask(ctx, saved.Item.Task)
	if err != nil || task.RootID != ref.RootID || task.ArchivedAt == "" {
		return "", ""
	}
	if verifyStoredProjectBinding(ctx, store, ref, turn.OwnerID, saved.Item.Task) != nil {
		return "", ""
	}
	state, err := store.ProjectCutover().ResolveTask(ctx, ref.RootID, saved.Item.Task)
	if err != nil || !state.Recorded || state.Owner != ProjectCutoverSideProject || state.Phase != ProjectCutoverPhaseActive || state.Binding.Ref != ref || state.Binding.OwnerID != turn.OwnerID {
		return "", ""
	}
	svc := turn.holder.service
	pilot := svc.taskPilot(turn.RootID, saved.Item.Task)
	if pilot != nil {
		if pilot.ActorID != saved.Actor || !turn.hasApprovalFor(ctx, pilot) || state.Generation != pilot.CutoverGeneration {
			return "", ""
		}
	} else {
		if store.scopeSource != nil {
			return "", ""
		}
		// Native bindings intentionally stop exposing a write pilot after archive.
		// Revalidate the persistent route and current owner for receipt access only.
		var revision int64
		err := store.db.QueryRowContext(ctx, `SELECT receipt_revision FROM project_task_routes WHERE root_id=? AND task_id=? AND project_id=? AND root_instance=? AND binding_revision=? AND generation=? AND phase='active'`, ref.RootID, saved.Item.Task, ref.ProjectID, ref.RootInstance, ref.Revision, state.Generation).Scan(&revision)
		if err != nil || revision <= 0 || saved.Actor == "" || saved.Actor != svc.ApprovalUser() || !svc.currentProjectOwner(ctx, projectDialogMainBinding(turn), &ProjectDialogActionPilot{ActorID: saved.Actor}) {
			return "", ""
		}
	}
	item.Task = saved.Item.Task
	if !reflect.DeepEqual(item, saved.Item) {
		return "conflict", ""
	}
	seq := 0
	decision := "batch:" + projectPayloadHash(ref.ProjectID+"\x00"+ref.RootInstance+"\x00"+item.RequestID)
	action := (projectCloseoutProposal{Ref: ref, Args: projectCloseoutArgs{TaskID: item.Task, ActionSeq: &seq}, Decision: decision}).actionID()
	return "receipt", batchCurrentReceipt(ctx, store, action, saved.Actor, item.Task, receipt)
}

func projectBatchDecision(ctx context.Context, turn *ProjectContextTurn, fallback string) string {
	if batch, ok := ctx.Value(projectBatchDecisionKey{}).(*projectBatchExecution); ok && batch.turn == turn {
		return batch.decision
	}
	return fallback
}
func markProjectBatchSubmitted(ctx context.Context, turn *ProjectContextTurn) {
	if batch, ok := ctx.Value(projectBatchDecisionKey{}).(*projectBatchExecution); ok && batch.turn == turn {
		batch.submitted = true
	}
}
