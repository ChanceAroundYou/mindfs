package mindfs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// projectTaskEdit is a partial, approval-gated edit of a project task plan.
// Nil fields are omitted; an empty depends_on slice clears dependencies.
type projectTaskEdit struct {
	Title      *string   `json:"title,omitempty"`
	Goal       *string   `json:"goal,omitempty"`
	Acceptance *[]string `json:"acceptance,omitempty"`
	Priority   *int      `json:"priority,omitempty"`
	DependsOn  *[]string `json:"depends_on,omitempty"`
}

func projectTaskEditSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"title":      map[string]any{"type": "string", "minLength": 1, "description": "更新任务标题；留空不允许。"},
			"goal":       map[string]any{"type": "string", "description": "任务目标；空字符串清空。"},
			"acceptance": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "完整替换验收条件；空数组清空。"},
			"priority":   map[string]any{"type": "integer", "minimum": 0, "maximum": 100},
			"depends_on": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "同根任务 ID；空数组清除依赖。"},
		},
		"additionalProperties": false,
	}
}

const projectTaskEditDDL = `CREATE TABLE IF NOT EXISTS project_task_edit_state (
 root_id TEXT NOT NULL,
 task_id TEXT NOT NULL,
 goal TEXT NOT NULL DEFAULT '',
 acceptance_json TEXT NOT NULL DEFAULT '[]',
 priority INTEGER NOT NULL DEFAULT 0,
 depends_on_json TEXT NOT NULL DEFAULT '[]',
 revision INTEGER NOT NULL DEFAULT 0,
 updated_at TEXT NOT NULL,
 PRIMARY KEY(root_id, task_id)
);`

var errProjectTaskEditStale = errors.New("project task edit: approval stamp is stale")

type projectTaskEditState struct {
	Goal       string   `json:"goal"`
	Acceptance []string `json:"acceptance"`
	Priority   int      `json:"priority"`
	DependsOn  []string `json:"depends_on"`
	Revision   int64    `json:"revision"`
}

func projectTaskEditStateFrom(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, rootID, taskID string) (projectTaskEditState, error) {
	var state projectTaskEditState
	var acceptanceJSON, dependsJSON string
	err := q.QueryRowContext(ctx, `SELECT goal,acceptance_json,priority,depends_on_json,revision FROM project_task_edit_state WHERE root_id=? AND task_id=?`, rootID, taskID).
		Scan(&state.Goal, &acceptanceJSON, &state.Priority, &dependsJSON, &state.Revision)
	if err == sql.ErrNoRows {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal([]byte(acceptanceJSON), &state.Acceptance); err != nil {
		return state, fmt.Errorf("project task edit: decode acceptance: %w", err)
	}
	if err := json.Unmarshal([]byte(dependsJSON), &state.DependsOn); err != nil {
		return state, fmt.Errorf("project task edit: decode dependencies: %w", err)
	}
	if state.Acceptance == nil {
		state.Acceptance = []string{}
	}
	if state.DependsOn == nil {
		state.DependsOn = []string{}
	}
	return state, nil
}

func projectTaskEditStamp(ctx context.Context, store *TaskStore, task Task, run *Runflow, edit projectTaskEdit) (string, error) {
	if store == nil || store.db == nil {
		return "", errors.New("project task edit: store not initialized")
	}
	current, err := store.GetTask(ctx, task.ID)
	if err != nil {
		return "", err
	}
	var state projectTaskEditState
	if tablePresent, err := projectTaskEditTablePresent(ctx, store.db); err != nil {
		return "", err
	} else if tablePresent {
		state, err = projectTaskEditStateFrom(ctx, store.db, current.RootID, current.ID)
		if err != nil {
			return "", err
		}
	}
	payload := struct {
		RootID    string               `json:"root_id"`
		TaskID    string               `json:"task_id"`
		Name      string               `json:"name"`
		Status    string               `json:"status"`
		StartedAt string               `json:"started_at"`
		State     projectTaskEditState `json:"state"`
		RunID     string               `json:"run_id"`
		Edit      projectTaskEdit      `json:"edit"`
	}{current.RootID, current.ID, current.Name, current.Status, current.StartedAt, state, "", edit}
	if run != nil {
		payload.RunID = run.ID
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func projectTaskEditTablePresent(ctx context.Context, db *sql.DB) (bool, error) {
	var exists int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM sqlite_master WHERE type='table' AND name='project_task_edit_state'`).Scan(&exists)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

func applyProjectTaskEdit(ctx context.Context, store *TaskStore, task Task, run *Runflow, edit projectTaskEdit, stamp string) (map[string]any, error) {
	if store == nil || store.db == nil {
		return nil, errors.New("project task edit: store not initialized")
	}
	if err := validateProjectTaskEdit(edit); err != nil {
		return nil, err
	}
	if _, err := store.db.ExecContext(ctx, projectTaskEditDDL); err != nil {
		return nil, err
	}
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	current, err := scanTask(tx.QueryRowContext(ctx, `SELECT `+taskSelectColumns+` FROM tasks WHERE id=?`, strings.TrimSpace(task.ID)))
	if err != nil {
		return nil, err
	}
	if current.RootID != task.RootID || current.RootID != store.root.ID {
		return nil, errors.New("project task edit: task/root mismatch")
	}
	state, err := projectTaskEditStateFrom(ctx, tx, current.RootID, current.ID)
	if err != nil {
		return nil, err
	}
	payload := struct {
		RootID    string               `json:"root_id"`
		TaskID    string               `json:"task_id"`
		Name      string               `json:"name"`
		Status    string               `json:"status"`
		StartedAt string               `json:"started_at"`
		State     projectTaskEditState `json:"state"`
		RunID     string               `json:"run_id"`
		Edit      projectTaskEdit      `json:"edit"`
	}{current.RootID, current.ID, current.Name, current.Status, current.StartedAt, state, "", edit}
	if run != nil {
		payload.RunID = run.ID
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	if stamp == "" || stamp != hex.EncodeToString(sum[:]) {
		return nil, errProjectTaskEditStale
	}
	if current.Status != StatusPending || current.StartedAt != "" || run != nil {
		return nil, fmt.Errorf("project task edit: task %s is started, active, or terminal", current.ID)
	}
	if edit.DependsOn != nil {
		if err := validateProjectTaskEditDependencies(ctx, tx, current.RootID, current.ID, *edit.DependsOn); err != nil {
			return nil, err
		}
	}
	if edit.Title != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET name=?,updated_at=? WHERE id=? AND root_id=?`, strings.TrimSpace(*edit.Title), time.Now().UTC().Format(time.RFC3339Nano), current.ID, current.RootID); err != nil {
			return nil, err
		}
	}
	if edit.Goal != nil {
		state.Goal = *edit.Goal
	}
	if edit.Acceptance != nil {
		state.Acceptance = append([]string{}, (*edit.Acceptance)...)
		for i := range state.Acceptance {
			state.Acceptance[i] = strings.TrimSpace(state.Acceptance[i])
		}
	}
	if edit.Priority != nil {
		state.Priority = *edit.Priority
	}
	if edit.DependsOn != nil {
		state.DependsOn = append([]string{}, (*edit.DependsOn)...)
		sort.Strings(state.DependsOn)
	}
	state.Revision++
	acceptanceJSON, _ := json.Marshal(state.Acceptance)
	dependsJSON, _ := json.Marshal(state.DependsOn)
	if _, err := tx.ExecContext(ctx, `INSERT INTO project_task_edit_state(root_id,task_id,goal,acceptance_json,priority,depends_on_json,revision,updated_at) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(root_id,task_id) DO UPDATE SET goal=excluded.goal,acceptance_json=excluded.acceptance_json,priority=excluded.priority,depends_on_json=excluded.depends_on_json,revision=excluded.revision,updated_at=excluded.updated_at`, current.RootID, current.ID, state.Goal, string(acceptanceJSON), state.Priority, string(dependsJSON), state.Revision, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}
	if err := recordProjectEffect(ctx, tx, task.ID, runIDOf(run), "manage"); err != nil {
		return nil, err
	}
	if effect, ok := ctx.Value(projectEffectKey{}).(projectEffect); ok {
		title := current.Name
		if edit.Title != nil {
			title = strings.TrimSpace(*edit.Title)
		}
		receipt, err := json.Marshal(map[string]any{
			"action_id": effect.action, "op": "update", "run_id": runIDOf(run),
			"started_at": time.Now().UTC(),
			"result":     map[string]any{"revision": state.Revision, "title": title, "goal": state.Goal, "acceptance": state.Acceptance, "priority": state.Priority, "depends_on": state.DependsOn},
		})
		if err != nil {
			return nil, err
		}
		if err := insertTaskEvent(ctx, tx, TaskEvent{ID: "management:" + effect.action, TaskID: task.ID, Type: "project_management", Payload: string(receipt), CreatedAt: time.Now().UTC()}); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return projectTaskEditInfo(ctx, store, current)
}

func validateProjectTaskEdit(edit projectTaskEdit) error {
	if edit.Title == nil && edit.Goal == nil && edit.Priority == nil && edit.Acceptance == nil && edit.DependsOn == nil {
		return ErrProjectActionSubmitInvalid
	}
	raw, _ := json.Marshal(edit)
	if len(raw) > 16000 {
		return ErrProjectActionSubmitInvalid
	}
	if _, sensitive := redactRouterReadContent(string(raw)); sensitive {
		return ErrRouterReadSensitive
	}
	if edit.Title != nil && strings.TrimSpace(*edit.Title) == "" {
		return errors.New("project task edit: title must not be empty")
	}
	if edit.Priority != nil && (*edit.Priority < 0 || *edit.Priority > 100) {
		return errors.New("project task edit: priority must be between 0 and 100")
	}
	if edit.Acceptance != nil {
		for _, item := range *edit.Acceptance {
			if strings.TrimSpace(item) == "" {
				return errors.New("project task edit: acceptance items must not be empty")
			}
		}
	}
	return nil
}

func validateProjectTaskEditDependencies(ctx context.Context, tx *sql.Tx, rootID, taskID string, deps []string) error {
	seen := map[string]bool{}
	for _, raw := range deps {
		id := strings.TrimSpace(raw)
		if raw != id || id == "" || id == taskID || seen[id] {
			return fmt.Errorf("project task edit: invalid or duplicate dependency %q", raw)
		}
		seen[id] = true
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM tasks WHERE id=? AND root_id=?`, id, rootID).Scan(&exists); err == sql.ErrNoRows {
			return fmt.Errorf("project task edit: dependency %q is not a task in this root", id)
		} else if err != nil {
			return err
		}
	}
	var hasRoutes bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type IN ('table','view') AND name='project_task_routes')`).Scan(&hasRoutes); err != nil {
		return err
	}
	if hasRoutes {
		var projectID string
		err := tx.QueryRowContext(ctx, `SELECT project_id FROM project_task_routes WHERE root_id=? AND task_id=?`, rootID, taskID).Scan(&projectID)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if err == nil {
			for _, raw := range deps {
				var dependencyProject string
				if err := tx.QueryRowContext(ctx, `SELECT project_id FROM project_task_routes WHERE root_id=? AND task_id=?`, rootID, strings.TrimSpace(raw)).Scan(&dependencyProject); err == sql.ErrNoRows {
					return fmt.Errorf("project task edit: dependency %q is not routed to project %s", raw, projectID)
				} else if err != nil {
					return err
				} else if dependencyProject != projectID {
					return fmt.Errorf("project task edit: dependency %q belongs to project %s, want %s", raw, dependencyProject, projectID)
				}
			}
		}
	}
	graph := map[string][]string{}
	rows, err := tx.QueryContext(ctx, `SELECT task_id,depends_on_json FROM project_task_edit_state WHERE root_id=?`, rootID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		var ids []string
		if err := json.Unmarshal([]byte(raw), &ids); err != nil {
			rows.Close()
			return err
		}
		graph[id] = ids
	}
	if err := rows.Close(); err != nil {
		return err
	}
	graph[taskID] = deps
	visiting, visited := map[string]bool{}, map[string]bool{}
	var visit func(string) bool
	visit = func(id string) bool {
		if visiting[id] {
			return false
		}
		if visited[id] {
			return true
		}
		visiting[id] = true
		for _, next := range graph[id] {
			if !visit(next) {
				return false
			}
		}
		delete(visiting, id)
		visited[id] = true
		return true
	}
	for id := range graph {
		if !visit(id) {
			return errors.New("project task edit: dependency cycle")
		}
	}
	return nil
}

func projectTaskEditInfo(ctx context.Context, store *TaskStore, task Task) (map[string]any, error) {
	if store == nil || store.db == nil {
		return nil, errors.New("project task edit: store not initialized")
	}
	tablePresent, err := projectTaskEditTablePresent(ctx, store.db)
	if err != nil {
		return nil, err
	}
	if !tablePresent {
		return map[string]any{}, nil
	}
	state, err := projectTaskEditStateForTask(ctx, store, task)
	if err != nil {
		return nil, err
	}
	if state.Revision == 0 {
		return map[string]any{}, nil
	}
	blocked := false
	for _, dep := range state.DependsOn {
		var status string
		if err := store.db.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id=? AND root_id=?`, dep, task.RootID).Scan(&status); err == sql.ErrNoRows || (err == nil && status != StatusSuccess) {
			blocked = true
		} else if err != nil {
			return nil, err
		}
	}
	return map[string]any{"goal": state.Goal, "acceptance": state.Acceptance, "priority": state.Priority, "depends_on": state.DependsOn, "blocked": blocked, "revision": state.Revision}, nil
}

func projectTaskEditStateForTask(ctx context.Context, store *TaskStore, task Task) (projectTaskEditState, error) {
	var state projectTaskEditState
	if store == nil || store.db == nil {
		return state, errors.New("project task edit: store not initialized")
	}
	present, err := projectTaskEditTablePresent(ctx, store.db)
	if err != nil || !present {
		return state, err
	}
	return projectTaskEditStateFrom(ctx, store.db, task.RootID, task.ID)
}

func checkProjectTaskEditRevision(ctx context.Context, store *TaskStore, taskID string, expected int64) error {
	task, err := store.GetTask(ctx, taskID)
	if err != nil {
		return err
	}
	state, err := projectTaskEditStateForTask(ctx, store, task)
	if err != nil {
		return err
	}
	if state.Revision != expected {
		return errProjectTaskEditStale
	}
	return nil
}

func checkProjectTaskDependenciesReady(ctx context.Context, store *TaskStore, task Task) error {
	state, err := projectTaskEditStateForTask(ctx, store, task)
	if err != nil {
		return err
	}
	for _, id := range state.DependsOn {
		var status string
		if err := store.db.QueryRowContext(ctx, `SELECT status FROM tasks WHERE root_id=? AND id=?`, task.RootID, id).Scan(&status); err == sql.ErrNoRows {
			return fmt.Errorf("project task edit: dependency %s is unavailable", id)
		} else if err != nil {
			return err
		} else if status != StatusSuccess {
			return fmt.Errorf("project task edit: dependency %s is %s", id, status)
		}
	}
	return nil
}

func projectTaskEditWorkflowVersion(version WorkflowVersion, state projectTaskEditState) WorkflowVersion {
	if strings.TrimSpace(state.Goal) == "" && len(state.Acceptance) == 0 {
		return version
	}
	version.Graph = cloneGraph(version.Graph)
	var lines []string
	if strings.TrimSpace(state.Goal) != "" {
		lines = append(lines, "Task goal: "+state.Goal)
	}
	if len(state.Acceptance) > 0 {
		lines = append(lines, "Acceptance criteria:")
		for _, item := range state.Acceptance {
			lines = append(lines, "- "+item)
		}
	}
	section := fmt.Sprintf("Approved project task plan (edit revision %d):\n%s", state.Revision, strings.Join(lines, "\n"))
	for i := range version.Graph.Nodes {
		node := &version.Graph.Nodes[i]
		if node.Kind != NodeKindAgent {
			continue
		}
		if node.Params == nil {
			node.Params = map[string]any{}
		}
		prompt, _ := node.Params["prompt"].(string)
		if strings.TrimSpace(prompt) == "" {
			prompt = "{previous_input}"
		}
		node.Params["prompt"] = strings.TrimRight(prompt, "\n") + "\n\n" + section
	}
	return version
}
