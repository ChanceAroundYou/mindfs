package kanban

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"mindfs/internal/dispatch"
)

type ordinaryCreateKey struct{}
type ordinaryLaunchKey struct{}
type ordinaryLaunch struct{ message QueuedMessage }

// OrdinaryLaunchReceipt records the exact user instruction consumed by a direct launch.
type OrdinaryLaunchReceipt struct {
	RootID      string
	TaskID      string
	MessageID   string
	RunID       string
	GraphHash   string
	Body        string
	PayloadJSON string
	BindingJSON string
	Generation  int64
}

func ensureOrdinarySchema(ctx context.Context, store *TaskStore) error {
	if err := ensureProjectContextSchema(ctx, store.db); err != nil {
		return err
	}
	_, err := store.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS ordinary_launch_receipts (task_id TEXT PRIMARY KEY, root_id TEXT NOT NULL, message_id TEXT NOT NULL UNIQUE, run_id TEXT NOT NULL UNIQUE, graph_hash TEXT NOT NULL, body TEXT NOT NULL, payload_json TEXT NOT NULL, binding_json TEXT NOT NULL, generation INTEGER NOT NULL)`)
	return err
}

func (s *Service) OrdinaryLaunchReceipt(ctx context.Context, rootID, taskID string) (OrdinaryLaunchReceipt, bool, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return OrdinaryLaunchReceipt{}, false, err
	}
	if err = ensureOrdinarySchema(ctx, store); err != nil {
		return OrdinaryLaunchReceipt{}, false, err
	}
	var r OrdinaryLaunchReceipt
	err = store.db.QueryRowContext(ctx, `SELECT root_id,task_id,message_id,run_id,graph_hash,body,payload_json,binding_json,generation FROM ordinary_launch_receipts WHERE root_id=? AND task_id=?`, rootID, taskID).Scan(&r.RootID, &r.TaskID, &r.MessageID, &r.RunID, &r.GraphHash, &r.Body, &r.PayloadJSON, &r.BindingJSON, &r.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

// CreateOrdinaryTask binds an optional trusted main context in the creation transaction.
func (s *Service) CreateOrdinaryTask(ctx context.Context, in CreateTaskInput, main *ProjectContext) (TaskDetail, error) {
	in.WorkflowChoice, in.WorkflowVersionID = strings.TrimSpace(in.WorkflowChoice), strings.TrimSpace(in.WorkflowVersionID)
	if in.WorkflowChoice != CommentWorkflowChoiceSpecified && (in.ProjectWorkflowSnapshot != nil || in.WorkflowVersionID != "") {
		return TaskDetail{}, errors.New("ordinary workflow snapshot requires an explicit version")
	}
	if in.WorkflowChoice == CommentWorkflowChoiceSpecified {
		if strings.TrimSpace(in.Input) == "" || in.WorkflowVersionID == "" {
			return TaskDetail{}, errors.New("ordinary workflow requires an instruction and version")
		}
		if in.ProjectWorkflowSnapshot == nil {
			v, err := s.ResolveProjectSelectedWorkflow(ctx, in.RootID, in.WorkflowVersionID)
			if err != nil {
				return TaskDetail{}, err
			}
			in.ProjectWorkflowSnapshot = &v
		}
		if (in.ProjectWorkflowSnapshot.Version != strings.TrimSpace(in.WorkflowVersionID) && in.ProjectWorkflowSnapshot.WorkflowID != strings.TrimSpace(in.WorkflowVersionID)) || !routineProjectGraph(in.ProjectWorkflowSnapshot.Graph) {
			return TaskDetail{}, errors.New("ordinary task requires selected routine workflow")
		}
	}
	if in.ProjectWorkflowSnapshot != nil {
		if err := checkSelectedProfile(ordinarySelection(in), in.ProjectWorkflowSnapshot.Graph); err != nil {
			return TaskDetail{}, err
		}
	}
	ctx = context.WithValue(ctx, ordinaryCreateKey{}, in)
	if main != nil {
		ctx = context.WithValue(ctx, boundProjectMainKey{}, *main)
	}
	detail, err := s.createTask(ctx, in, true, nil)
	if err != nil {
		return detail, err
	}
	if main != nil && s.SyncBoundProjectTaskIndex(ctx, *main, detail.Task.ID) != nil {
		detail.ProjectHandoffPending = true
	}
	if strings.TrimSpace(in.Input) == "" || (in.StartImmediately != nil && !*in.StartImmediately) {
		return detail, nil
	}
	_, err = s.StartOrdinaryTask(ctx, in.RootID, detail.Task.ID)
	updated, getErr := s.GetTask(ctx, in.RootID, detail.Task.ID)
	if getErr == nil {
		updated.ProjectHandoffPending = detail.ProjectHandoffPending
		detail = updated
	}
	return detail, err
}

// StartOrdinaryTask handles only ordinary creation intents; the bool distinguishes legacy tasks.
func (s *Service) StartOrdinaryTask(ctx context.Context, rootID, taskID string) (bool, error) {
	return s.startOrdinaryTask(ctx, rootID, taskID, false)
}

func (s *Service) startOrdinaryTask(ctx context.Context, rootID, taskID string, resume bool) (bool, error) {
	store, err := s.taskStore(rootID)
	if err != nil {
		return false, err
	}
	var ordinary bool
	err = store.db.QueryRowContext(ctx, `SELECT COALESCE(json_extract(payload_json,'$.ordinary_intake'),0) FROM task_events WHERE task_id=? AND type='task_created' ORDER BY created_at LIMIT 1`, taskID).Scan(&ordinary)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || !ordinary {
		return false, err
	}
	unlock := lockRouteLaunch("ordinary:"+taskID, 0)
	defer unlock()
	if err = ensureOrdinarySchema(ctx, store); err != nil {
		return true, err
	}
	_, exists, err := s.OrdinaryLaunchReceipt(ctx, rootID, taskID)
	if err != nil || exists {
		return true, err
	}
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return true, err
	}
	if isTerminalStatus(task.Status) {
		return true, nil
	}
	if err = rejectActiveTerminalScope(ctx, store, taskID); err != nil {
		return true, err
	}
	msg, err := store.MessageQueue().GetMessage(ctx, "project-initial-"+taskID)
	if errors.Is(err, ErrMessageNotFound) {
		var input string
		if e := store.db.QueryRowContext(ctx, `SELECT COALESCE(json_extract(payload_json,'$.input'),'') FROM task_events WHERE task_id=? AND type='task_created' ORDER BY rowid LIMIT 1`, taskID).Scan(&input); e != nil {
			return true, e
		}
		if strings.TrimSpace(input) == "" {
			return true, nil
		}
		return true, errors.New("ordinary initial message is missing or cancelled")
	}
	if err != nil {
		return true, err
	}
	p, err := decodeTaskMessagePayload(msg.PayloadJSON)
	if err != nil {
		return true, err
	}
	if !p.OrdinaryInitial || msg.RootID != rootID || msg.TaskID != taskID || (msg.State != MessageStateQueued && !(resume && msg.State == MessageStateBlocked)) {
		return true, errors.New("invalid ordinary initial message")
	}
	if err = validateDeferredProjectSelection(ctx, store, msg, p); err != nil {
		return true, err
	}
	if task.CreateWorktree && (task.WorktreePath == "" || !worktreeDirUsable(task.WorktreePath)) {
		return true, errors.New("task worktree unavailable")
	}
	activity, err := s.ActivityServiceForRoot(rootID)
	if err != nil {
		return true, err
	}
	if activity.executor == nil || s.workflowNodeRunner() == nil {
		return true, errors.New("workflow executor not configured")
	}
	fact := &ordinaryLaunch{message: msg}
	launchCtx := context.WithValue(ctx, ordinaryLaunchKey{}, fact)
	runID := routeLaunchRunID("ordinary:"+taskID, 0)
	if p.WorkflowChoice == CommentWorkflowChoiceSpecified {
		if p.ProjectWorkflowSnapshot == nil || (p.ProjectWorkflowSnapshot.Version != p.WorkflowVersionID && p.ProjectWorkflowSnapshot.WorkflowID != p.WorkflowVersionID) || !routineProjectGraph(p.ProjectWorkflowSnapshot.Graph) {
			return true, errors.New("ordinary workflow snapshot invalid")
		}
		if err := checkSelectedProfile(p.selection(), p.ProjectWorkflowSnapshot.Graph); err != nil {
			return true, err
		}
		_, err = activity.persistRunflow(launchCtx, task, *p.ProjectWorkflowSnapshot, msg.ID, nil, "", runID)
	} else {
		selection := p.selection()
		if selection.Agent == "" {
			selection.Agent = workflowAgentDefault
			if selection.Model != "" && !isWorkflowHarnessDefault(selection.Model) {
				agent, ok := dispatch.ResolveAgent(selection.Model)
				if !ok {
					return true, fmt.Errorf("ordinary worker model %q has no matching agent", selection.Model)
				}
				selection.Agent = agent
			}
		}
		if err := validateWorkflowNodeModel(WorkflowNodeAgentProfileOf(builtinWorkflowGraph(selection, "").Nodes[0]), "", "start"); err != nil {
			return true, err
		}
		_, err = activity.persistBuiltInRun(launchCtx, task, msg.Body, msg.ID, nil, selection, runID)
	}
	return true, err
}

func commitOrdinaryLaunch(ctx context.Context, tx *sql.Tx, run *Runflow, fact *ordinaryLaunch) error {
	m := fact.message
	if m.State == MessageStateBlocked {
		// Only an explicit Resume can reach this path. Release the initial
		// instruction and its confirmed pause atomically with Run creation.
		now := time.Now().UTC()
		res, err := tx.ExecContext(ctx, `UPDATE stop_scopes SET state='reauthorized',updated_at=?
 WHERE task_id=? AND terminal=0 AND kind='stop_run' AND state='confirmed'
 AND (SELECT type FROM task_events WHERE task_id=? AND type IN ('task_paused','resumed','task_failed','cancelled','completed','reopened') ORDER BY rowid DESC LIMIT 1)='task_paused'`, formatProjectTime(now), m.TaskID, m.TaskID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.New("ordinary initial pause is not confirmed")
		}
		if err = insertTaskEvent(ctx, tx, TaskEvent{ID: newID("event"), TaskID: m.TaskID, Type: "resumed", Payload: "{}", CreatedAt: now}); err != nil {
			return err
		}
	}
	var valid bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks t JOIN message_queue m ON m.task_id=t.id WHERE t.id=? AND t.root_id=? AND t.status='pending' AND t.archived_at='' AND m.id=? AND m.state=? AND m.body=? AND m.payload_json=? AND NOT EXISTS(SELECT 1 FROM stop_scopes s WHERE s.task_id=t.id AND (s.terminal=1 OR s.kind='stop_run') AND s.state IN ('sealed','confirmed')))`, run.TaskID, m.RootID, m.ID, m.State, m.Body, m.PayloadJSON).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return errors.New("ordinary launch instruction changed or task stopped")
	}
	var eventRaw string
	if err := tx.QueryRowContext(ctx, `SELECT payload_json FROM task_events WHERE task_id=? AND type='task_created' ORDER BY rowid LIMIT 1`, run.TaskID).Scan(&eventRaw); err != nil {
		return err
	}
	var event struct {
		Ordinary bool            `json:"ordinary_intake"`
		Binding  *ProjectContext `json:"ordinary_binding"`
		Intent   struct {
			Snapshot *WorkflowVersion `json:"workflow_snapshot"`
		} `json:"dispatch_intent"`
	}
	if err := json.Unmarshal([]byte(eventRaw), &event); err != nil || !event.Ordinary {
		return errors.New("ordinary creation identity unavailable")
	}
	if expected := event.Intent.Snapshot; expected != nil {
		p, err := decodeTaskMessagePayload(m.PayloadJSON)
		if err != nil || p.ProjectWorkflowSnapshot == nil || p.ProjectWorkflowSnapshot.Version != expected.Version ||
			p.ProjectWorkflowSnapshot.WorkflowID != expected.WorkflowID || WorkflowGraphHash(p.ProjectWorkflowSnapshot.Graph) != WorkflowGraphHash(expected.Graph) {
			return errors.New("selected workflow snapshot changed")
		}
	}
	bindingJSON := ""
	var generation int64
	if event.Binding != nil {
		b := event.Binding
		err = tx.QueryRowContext(ctx, `SELECT generation FROM project_task_routes WHERE root_id=? AND task_id=? AND project_id=? AND owner_id=? AND node_id=? AND root_instance=? AND binding_revision=? AND phase='active' AND owner_side='project'`, m.RootID, run.TaskID, b.ProjectID, b.OwnerID, b.NodeID, b.RootInstance, b.Revision).Scan(&generation)
		if err != nil {
			return fmt.Errorf("ordinary project binding changed: %w", err)
		}
		raw, marshalErr := json.Marshal(b)
		if marshalErr != nil {
			return marshalErr
		}
		bindingJSON = string(raw)
	} else {
		var bound bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM project_contexts WHERE root_id=? AND task_id=?)`, m.RootID, run.TaskID).Scan(&bound); err != nil {
			return err
		}
		if bound {
			return errors.New("ordinary task unexpectedly project bound")
		}
	}
	if !routineProjectGraph(run.Graph) {
		return errors.New("ordinary launch graph is not routine")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO ordinary_launch_receipts(task_id,root_id,message_id,run_id,graph_hash,body,payload_json,binding_json,generation) VALUES(?,?,?,?,?,?,?,?,?)`, run.TaskID, m.RootID, m.ID, run.ID, run.GraphHash, m.Body, m.PayloadJSON, bindingJSON, generation)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM message_queue WHERE id=? AND state=? AND body=? AND payload_json=?`, m.ID, m.State, m.Body, m.PayloadJSON)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("ordinary launch message changed")
	}
	return nil
}

func ordinarySelection(in CreateTaskInput) TurnSelection {
	return TurnSelection{Agent: in.Agent, Model: in.Model, Effort: in.Effort, FastService: in.FastService, Mode: in.Mode}.normalized()
}

// Cancellation deletes the only executable copy. Recovery must never
// reconstruct a cancelled instruction from event text.
func (s *TaskStore) enqueueOrdinaryTx(ctx context.Context, tx *sql.Tx, task Task, in CreateTaskInput) error {
	choice, version, err := normalizeCreateTaskWorkflow(in.WorkflowChoice, in.WorkflowVersionID)
	if err != nil {
		return err
	}
	choice, err = normalizeWorkflowChoice(choice)
	if err != nil {
		return err
	}
	sel := ordinarySelection(in)
	source, origin := "user", ProjectDialogOriginUser
	if split, ok := ProjectTaskSplitFromContext(ctx); ok && split.Launch == "ordinary" {
		source, origin = "project-owner", ProjectDialogOriginEvent
	}
	p, err := json.Marshal(taskMessagePayload{OrdinaryInitial: true, Deferred: true, Source: source, Origin: origin, Timeline: "task",
		WorkflowChoice: choice, WorkflowVersionID: derefTaskMessageVersion(version), ProjectWorkflowSnapshot: in.ProjectWorkflowSnapshot,
		Agent: sel.Agent, Model: sel.Model, Effort: sel.Effort, FastService: sel.FastService, AgentMode: sel.Mode})
	if err != nil {
		return err
	}
	id := "project-initial-" + task.ID
	body := in.Input
	if split, ok := ProjectTaskSplitFromContext(ctx); ok && split.Launch == "ordinary" && split.Goal != "" {
		body += "\n\n本项交付范围（项目负责人拆分）\n" + split.Goal
	}
	_, _, err = s.MessageQueueTx(tx).Enqueue(ctx, QueuedMessage{ID: id, RootID: task.RootID, TaskID: task.ID, Body: body, State: MessageStateQueued, TargetKind: MessageTargetRouter, IdempotencyKey: taskMessageKeyPrefixFresh + id, PayloadJSON: string(p)})
	return err
}
