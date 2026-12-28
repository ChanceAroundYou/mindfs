package kanban

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type projectRunStartFactKey struct{}

// A fresh workflow is allowed for a first run, a newly accepted stage, or an
// original user message received after the preceding work. A renamed graph or
// another run ID is not a new fact. The writer repeats this under the run insert.
func guardProjectRunRestartTx(ctx context.Context, tx *sql.Tx, prior, next *Runflow, record bool) error {
	if prior == nil || prior.TriggeredBy == WorkflowTriggeredByLegacyImport {
		return nil
	}
	cutoff := prior.CreatedAt
	var latest string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(e.created_at),'') FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND ((e.type=? AND json_extract(e.payload_json,'$.project_repair_fact') IS NOT NULL) OR (e.type=? AND json_extract(e.payload_json,'$.reason') IN ('project_repair','project_resume')) OR e.type=?)`, prior.TaskID, projectCorrectionFactEvent, WorkflowEventNodeRetried, correctionQueued).Scan(&latest)
	if err != nil {
		return err
	}
	if t := parseRouterTime(latest); t.After(cutoff) {
		cutoff = t
	}
	var effectAt string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(created_at),'') FROM task_events WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.kind')='request_repair'`, prior.TaskID).Scan(&effectAt)
	if err != nil {
		return err
	}
	if t := parseRouterTime(effectAt); t.After(cutoff) {
		cutoff = t
	}
	// Accepted owner evidence belongs to the immediately preceding run.
	var acceptedAt string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(created_at),'') FROM task_events WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.kind')='record_acceptance' AND json_extract(payload_json,'$.owner_outcome')='complete' AND json_extract(payload_json,'$.run_id')=?`, prior.TaskID, prior.ID).Scan(&acceptedAt)
	if err != nil {
		return err
	}
	fact := "accepted:" + prior.ID
	if !parseRouterTime(acceptedAt).After(cutoff) {
		var body, at string
		err = tx.QueryRowContext(ctx, `SELECT json_extract(brief_json,'$.trigger.user_message.body'),COALESCE(NULLIF(json_extract(brief_json,'$.trigger.user_message.at'),''),created_at) FROM router_decisions WHERE task_id=? AND trigger_kind=? AND json_valid(brief_json) AND json_type(brief_json,'$.trigger.user_message.body')='text' ORDER BY created_at DESC,id DESC LIMIT 1`, prior.TaskID, string(RouterTriggerUserMessage)).Scan(&body, &at)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		projectBody, projectAt, projectErr := projectUserMessageTx(ctx, tx, prior.TaskID, "")
		if projectErr != nil && !errors.Is(projectErr, sql.ErrNoRows) {
			return projectErr
		}
		if projectErr == nil && parseRouterTime(projectAt).After(parseRouterTime(at)) {
			body, at = projectBody, projectAt
		}
		if body == "" || !parseRouterTime(at).After(cutoff) {
			return errProjectRepairNoNewFact
		}
		fact = "user_message:" + projectPayloadHash(body)
		var consumed bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM runflow_events e JOIN runflows r ON r.id=e.run_id WHERE r.task_id=? AND e.type=? AND json_extract(e.payload_json,'$.project_repair_fact')=?)`, prior.TaskID, projectCorrectionFactEvent, fact).Scan(&consumed)
		if err != nil {
			return err
		}
		if consumed {
			return projectRepairDuplicateTx(ctx, tx, prior.TaskID)
		}
	}
	if !record {
		return nil
	}
	_, err = appendRunflowEventTx(ctx, tx, RunflowEvent{RunID: next.ID, Type: projectCorrectionFactEvent, Payload: map[string]any{"project_repair_fact": fact, "operation": "new_run", "category": "stage", "previous_run": prior.ID}, CreatedAt: time.Now().UTC()})
	return err
}

// Used before any project launch side effects; the insert transaction repeats it.
func preflightProjectRunRestart(ctx context.Context, store *TaskStore, taskID string) error {
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var engine, id string
	err = tx.QueryRowContext(ctx, `SELECT engine,runflow_id FROM task_execution_engines WHERE task_id=?`, taskID).Scan(&engine, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if engine != EngineWorkflow || id == "" {
		return nil
	}
	prior, err := scanRunflow(tx.QueryRowContext(ctx, `SELECT `+runflowColumns+` FROM runflows WHERE id=?`, id))
	if err != nil {
		return err
	}
	return guardProjectRunRestartTx(ctx, tx, prior, nil, false)
}

// Project-dialog messages are scoped through the task's current project
// context and owner. Background events are not user instructions.
func projectUserMessageTx(ctx context.Context, tx *sql.Tx, taskID, messageID string) (string, string, error) {
	for _, table := range []string{"project_dialog_messages", "project_contexts"} {
		present, err := projectExecTablePresent(ctx, tx, table)
		if err != nil {
			return "", "", err
		}
		if !present {
			return "", "", sql.ErrNoRows
		}
	}
	query := `SELECT m.body,m.created_at FROM project_dialog_messages m JOIN project_contexts c ON c.project_id=m.project_id AND c.root_id=m.root_id AND c.owner_id=m.owner_id JOIN tasks t ON t.id=c.task_id AND t.root_id=c.root_id WHERE c.task_id=? AND m.origin=? AND (m.context_key=c.context_key OR m.context_key=?)`
	args := []any{taskID, ProjectDialogOriginUser, ProjectMainContextKey}
	if messageID != "" {
		query += ` AND m.id=?`
		args = append(args, messageID)
	}
	query += ` ORDER BY m.created_at DESC,m.seq DESC LIMIT 1`
	var body, at string
	err := tx.QueryRowContext(ctx, query, args...).Scan(&body, &at)
	return body, at, err
}
