package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
)

// Keep automatic slots stable across retries. The existing decision ledger
// compares the complete proposal, so a collision is a conflict, never a replay
// of an unrelated operation. Use a value representable by JSON clients.
func projectAutoSeq(v any) int {
	b, _ := json.Marshal(v)
	n, _ := strconv.ParseUint(projectPayloadHash(string(b))[:13], 16, 52)
	return int(n | 1<<52)
}

// A project selector resolves identity only. The bound tool must still
// validate the target against this turn before reading evidence or writing.
func resolveProjectSelector(ctx context.Context, store *TaskStore, turn *ProjectContextTurn, selector string) (string, error) {
	if selector == "" || store == nil || store.root.ID != turn.RootID || turn.ContextKey != ProjectMainContextKey {
		return "", ErrProjectCutoverTargetMismatch
	}
	opts, err := projectTaskFilter(selector)
	if err != nil {
		return "", err
	}
	scope := projectDialogMainBinding(turn)
	opts.projectMain, opts.Limit = &scope, 2
	tasks, err := store.ListTasks(ctx, opts)
	if err != nil {
		return "", errors.New("TASK_LOOKUP_UNAVAILABLE")
	}
	if len(tasks) != 1 || tasks[0].RootID != turn.RootID {
		return "", ErrProjectCutoverTargetMismatch
	}
	return tasks[0].ID, nil
}

// Never infer a write target from the last historical run. A direct
// conversation must have no runs, even if its engine row has disappeared.
func projectBoundRun(ctx context.Context, store *TaskStore, id string) (*Runflow, error) {
	return projectBoundRunFrom(ctx, store.db, id)
}

func projectBoundRunFrom(ctx context.Context, q queryRower, id string) (*Runflow, error) {
	e, err := taskEngineOf(ctx, q, id)
	if err != nil {
		return nil, err
	}
	if e.Engine == EngineConversation && e.RunflowID == "" {
		var history bool
		if err = q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM runflows WHERE task_id=?)", id).Scan(&history); err != nil {
			return nil, err
		}
		if !history {
			return nil, nil
		}
	}
	if e.Engine != EngineWorkflow || !projectHintID(e.RunflowID) {
		return nil, ErrProjectCutoverTargetMismatch
	}
	run, err := scanRunflow(q.QueryRowContext(ctx, "SELECT "+runflowColumns+" FROM runflows WHERE id=?", e.RunflowID))
	if err != nil {
		return nil, err
	}
	if run == nil || run.TaskID != id || run.ID != e.RunflowID {
		return nil, ErrProjectCutoverTargetMismatch
	}
	return run, nil
}

// Remember only the execution identity the caller saw. An implicit target
// must never move to a replacement run between observation and submission.
type projectObservedRun struct {
	id       string
	revision int
}

func (t *ProjectContextTurn) observeProjectRun(task string, progress map[string]any) {
	if progress["run_state"] != "current" && progress["run_state"] != "no_current_run" {
		return
	}
	id, _ := progress["run_id"].(string)
	revision, _ := progress["revision"].(int)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.observedRuns == nil {
		t.observedRuns = make(map[string]projectObservedRun)
	}
	t.observedRuns[task] = projectObservedRun{id, revision}
}

func (t *ProjectContextTurn) matchesObservedRun(kind, task string, run *Runflow) bool {
	t.mu.RLock()
	defer t.mu.RUnlock()
	r, ok := t.observedRuns[task]
	if !ok {
		return true
	}
	if r.id != runIDOf(run) {
		return false
	}
	// A scheduled check follows a Run, never a particular graph revision.
	return run == nil || r.revision == run.Revision || kind == "schedule_check" && r.id != "" && run.Revision > r.revision
}
