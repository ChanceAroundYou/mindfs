package kanban

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strconv"
	"strings"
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
	var acceptedAt, action, outcome string
	err = tx.QueryRowContext(ctx, `SELECT created_at,COALESCE(json_extract(payload_json,'$.action_id'),''),COALESCE(json_extract(payload_json,'$.owner_outcome'),'')
 FROM task_events WHERE task_id=? AND type='project_effect' AND json_extract(payload_json,'$.kind')='record_acceptance'
 AND json_extract(payload_json,'$.run_id')=? ORDER BY rowid DESC LIMIT 1`, prior.TaskID, prior.ID).Scan(&acceptedAt, &action, &outcome)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	verified, _ := ctx.Value(verifiedStageKey{}).(string)
	fact := "accepted:" + prior.ID
	if outcome != "complete" || action == "" || action != verified || !parseRouterTime(acceptedAt).After(cutoff) {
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
		fact = "user_message:" + projectPayloadHash(strings.TrimSpace(body))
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
	first, hasFirst, readErr := ordinaryUserMessage(ctx, tx, taskID)
	if readErr != nil {
		return "", "", readErr
	}
	if hasFirst && messageID == first.ID {
		return first.Body, formatProjectTime(first.At), nil
	}
	for _, table := range []string{"project_dialog_messages", "project_contexts"} {
		present, err := projectExecTablePresent(ctx, tx, table)
		if err != nil {
			return "", "", err
		}
		if !present {
			if hasFirst && messageID == "" {
				return first.Body, formatProjectTime(first.At), nil
			}
			return "", "", sql.ErrNoRows
		}
	}
	// A workspace question, system-generated proposal or instruction for a
	// sibling task is never a reason to start this task again. The ordinary
	// task conversation is forwarded to project-main with a typed source.
	query := `SELECT m.body,m.created_at FROM project_dialog_messages m
 JOIN project_contexts c ON c.project_id=m.project_id AND c.root_id=m.root_id AND c.owner_id=m.owner_id
 JOIN tasks t ON t.id=c.task_id AND t.root_id=c.root_id
 WHERE c.task_id=? AND m.origin=? AND c.context_key='task-'||t.id AND m.source<>'pilot'
 AND (m.context_key=c.context_key OR
 (m.context_key=? AND m.timeline='task-instruction' AND m.source='task:'||t.id)`
	args := []any{taskID, ProjectDialogOriginUser, ProjectMainContextKey}
	if messageID != "" {
		// A repair may explicitly cite a workspace instruction naming this
		// card. Never pick a generic project message as an implicit restart.
		query += `) AND m.id=?`
		args = append(args, messageID)
	} else {
		query += ")"
	}
	query += ` ORDER BY m.created_at DESC,m.seq DESC LIMIT 1`
	var body, at string
	err := tx.QueryRowContext(ctx, query, args...).Scan(&body, &at)
	if errors.Is(err, sql.ErrNoRows) && messageID != "" {
		var number int
		err = tx.QueryRowContext(ctx, `SELECT m.body,m.created_at,t.task_number FROM project_dialog_messages m
 JOIN project_contexts c ON c.project_id=m.project_id AND c.root_id=m.root_id AND c.owner_id=m.owner_id
 JOIN tasks t ON t.id=c.task_id AND t.root_id=c.root_id
 WHERE c.task_id=? AND c.context_key='task-'||t.id AND m.id=? AND m.origin=?
 AND m.context_key=? AND m.source='workspace' AND m.timeline='project-main'`, taskID, messageID, ProjectDialogOriginUser, ProjectMainContextKey).Scan(&body, &at, &number)
		if err == nil {
			body = projectRepairInstruction(body, taskID, number)
			if body == "" {
				return "", "", sql.ErrNoRows
			}
		}
	}
	if hasFirst && messageID == "" && (errors.Is(err, sql.ErrNoRows) || err == nil && first.At.After(parseRouterTime(at))) {
		return first.Body, formatProjectTime(first.At), nil
	}
	return body, at, err
}

var projectTaskNumberReference = regexp.MustCompile(`#([0-9]+)`)
var projectFullTaskReference = regexp.MustCompile(`task_[A-Za-z0-9_-]+`)
var projectLegacyTaskReference = regexp.MustCompile(`\btask-[A-Za-z0-9_-]+`)

// Only an explicitly cited workspace message may supply instructions for
// several tasks. Hash the target's own lines so editing a sibling instruction
// cannot make a previously dispatched correction new. Reports stay single-card.
func projectRepairInstruction(body, taskID string, number int) string {
	if projectMessageNamesOnlyTask(body, taskID, number) {
		single := true
		for _, id := range projectLegacyTaskReference.FindAllString(body, -1) {
			if id != taskID {
				single = false
				break
			}
		}
		if single {
			return body
		}
	}
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if projectMessageNamesTask(line, taskID, number, false) {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func projectMessageNamesOnlyTask(body, taskID string, number int) bool {
	return projectMessageNamesTask(body, taskID, number, true)
}

func projectMessageNamesTask(body, taskID string, number int, exclusive bool) bool {
	ids := projectFullTaskReference.FindAllStringIndex(body, -1)
	hasID := false
	for _, loc := range ids {
		if loc[0] > 0 && (body[loc[0]-1] >= 'a' && body[loc[0]-1] <= 'z' || body[loc[0]-1] >= 'A' && body[loc[0]-1] <= 'Z' || body[loc[0]-1] >= '0' && body[loc[0]-1] <= '9' || body[loc[0]-1] == '_') {
			return false
		}
		if body[loc[0]:loc[1]] == taskID {
			hasID = true
		} else if exclusive {
			return false
		}
	}
	// Historical task IDs may not have the task_ prefix. Require complete
	// ASCII token boundaries, never a substring of a sibling identifier.
	if len(ids) == 0 && taskID != "" {
		for _, loc := range regexp.MustCompile(regexp.QuoteMeta(taskID)).FindAllStringIndex(body, -1) {
			word := func(b byte) bool {
				return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-'
			}
			if (loc[0] == 0 || !word(body[loc[0]-1])) && (loc[1] == len(body) || !word(body[loc[1]])) {
				hasID = true
			}
		}
	}
	hasNumber, valid := projectTaskNumberMatch(body, number, exclusive)
	if !valid {
		return false
	}
	return hasID || hasNumber
}

// A workspace message can name a card by number only when every explicit
// number in it resolves to that same card. Never infer an implicit restart.
func projectMessageNamesOnlyTaskNumber(body string, number int) bool {
	found, valid := projectTaskNumberMatch(body, number, true)
	return found && valid
}

func projectTaskNumberMatch(body string, number int, exclusive bool) (found, valid bool) {
	for _, m := range projectTaskNumberReference.FindAllStringSubmatchIndex(body, -1) {
		if m[0] > 0 && ((body[m[0]-1] >= '0' && body[m[0]-1] <= '9') || body[m[0]-1] == '#') {
			return false, false
		}
		if m[1] < len(body) && ((body[m[1]] >= 'a' && body[m[1]] <= 'z') || (body[m[1]] >= 'A' && body[m[1]] <= 'Z') || body[m[1]] == '_') {
			return false, false
		}
		n, err := strconv.Atoi(body[m[2]:m[3]])
		if err != nil || n <= 0 || body[m[2]:m[3]] != strconv.Itoa(n) || exclusive && n != number {
			return false, false
		}
		found = found || n == number
	}
	return found, true
}

// Check the actual delivery outside the SQLite writer lock. The transaction
// then checks that this is still the latest applied decision for this run.
type verifiedStageKey struct{}

func (e *projectRunflowActionExecutor) withVerifiedStage(ctx context.Context, task Task) context.Context {
	run, found, err := e.svc.runflowForTask(ctx, e.store, task.ID)
	if err != nil || !found || run == nil {
		return ctx
	}
	prior, err := lastOwnerReceipt(ctx, e.store, task.ID, run.ID)
	if err != nil || prior.decision == nil || prior.decision.Outcome != "complete" {
		return ctx
	}
	evidence, err := readOwnerEvidence(ctx, e.svc, e.store, task, run, prior)
	if err != nil || !strings.HasPrefix(prior.stamp, "owner:"+evidence.baseline.Commit+":"+evidence.digest+":") {
		return ctx
	}
	return context.WithValue(ctx, verifiedStageKey{}, prior.action)
}
