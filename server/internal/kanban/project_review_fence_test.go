package kanban

import (
	"errors"
	"testing"
)

func TestProjectReviewFenceRejectsStaleWriters(t *testing.T) {
	ctx := t.Context()
	f := newLCCloseout(t)
	id := f.tasks["task-a"]
	p := projectCloseoutProposal{Kind: "complete_task", Args: projectCloseoutArgs{TaskID: id, RunID: f.runID}}
	a, err := bindReviewFence(ctx, f.store, p)
	must(t, err, "first writer")
	b, err := bindReviewFence(ctx, f.store, p)
	must(t, err, "recovery writer")
	tieredReviewRow(t, f, "other", f.tasks["task-b"], "", "running", 1, "[]", "")
	tx, err := f.store.db.BeginTx(ctx, nil)
	must(t, err, "start")
	err = checkReviewFence(a, tx, id)
	tx.Rollback()
	must(t, err, "unrelated review")
	tieredReviewRow(t, f, "late", id, f.runID, "failed", 1, `["new counterexample"]`, "review did not pass")
	scope := StopScope{ScopeID: "terminal:" + id, RootID: f.rootID, TaskID: id, Terminal: true, TerminalStatus: StatusSuccess, Kind: stopScopeKindTerminal, State: StopScopeStateSealed}
	must(t, ensureStopScopeSchema(ctx, f.store.db), "stop schema")
	for _, err := range []error{writeStopScope(a, f.store.db, scope), writeStopScope(b, f.store.db, scope)} {
		if !errors.Is(err, ErrProjectActionSubmitConflict) {
			t.Fatalf("stale writer: %v", err)
		}
	}
	if _, err := loadStopScope(ctx, f.store.db, scope.ScopeID); !errors.Is(err, ErrStopScopeNotFound) {
		t.Fatalf("left stale seal: %v", err)
	}
	tieredReviewRow(t, f, "running", id, f.runID, "running", 1, "[]", "")
	if _, err := bindReviewFence(ctx, f.store, p); !errors.Is(err, ErrWorkflowTurnActive) {
		t.Fatalf("running: %v", err)
	}
}
