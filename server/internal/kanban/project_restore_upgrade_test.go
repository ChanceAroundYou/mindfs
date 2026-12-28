package kanban

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
)

// Exercise migrations on the same persistent database used for the cutover,
// including a claim whose effect must be reconciled before rollback.
func TestProjectRestoreUpgradePersistentCutover(t *testing.T) {
	e := lcNewExecEnv(t)
	ctx := context.Background()
	legacy := lcExecRunAction(0, "legacy delivered")
	if err := e.applyLegacy("legacy-original", legacy); err != nil {
		t.Fatal(err)
	}
	e.finishRuns()
	e.transitionTo(ProjectCutoverSideProject)
	e.seedFollowUpInstruction()
	action := e.seedProjectAction("project-original", 0, "project delivered")
	receipt, err := e.projectExecutor().Execute(ctx, action)
	if err != nil || receipt.RunID == "" {
		t.Fatalf("project execution: %+v %v", receipt, err)
	}
	e.finishRuns()
	state := e.cutoverState()
	co := e.store.ProjectCutover()
	pending := ProjectCutoverClaimRequest{RootID: e.rootID, TaskID: e.taskID, Binding: state.Binding, ExpectedGeneration: state.Generation, Side: ProjectCutoverSideProject, EffectID: "in-flight"}
	if _, err := co.ClaimExecution(ctx, pending); err != nil {
		t.Fatal(err)
	}
	frozen := e.freezeOnly()
	req := ProjectCutoverRequest{RootID: e.rootID, TaskID: e.taskID, Binding: frozen.Binding, ExpectedGeneration: frozen.Generation}
	if _, err := co.RollbackToLegacy(ctx, req); !errors.Is(err, ErrProjectCutoverPendingEffects) {
		t.Fatalf("rollback with pending claim: %v", err)
	}
	if err := e.applyLegacy("frozen-new", lcExecRunAction(0, "blocked")); !errors.Is(err, ErrProjectCutoverFrozen) {
		t.Fatalf("frozen legacy action: %v", err)
	}

	snapshot := func() [][]any {
		return projectMigrationRows(t, e.store.db, "SELECT * FROM project_task_cutover_claims ORDER BY effect_id")
	}
	before := snapshot()
	if len(before) != 3 {
		t.Fatalf("claims before migration = %v", before)
	}
	for i := 0; i < 2; i++ {
		if err := MigrateTaskSchemaKeepingLegacyTables(e.store.db); err != nil {
			t.Fatal(err)
		}
		if got := snapshot(); !reflect.DeepEqual(got, before) {
			t.Fatalf("migration %d changed claims: before %v after %v", i+1, before, got)
		}
	}
	e.reopen()
	if got := snapshot(); !reflect.DeepEqual(got, before) {
		t.Fatalf("reopen changed claims: %v", got)
	}
	co = e.store.ProjectCutover()
	if _, err := co.RollbackToLegacy(ctx, req); !errors.Is(err, ErrProjectCutoverPendingEffects) {
		t.Fatalf("pending claim lost after reopen: %v", err)
	}
	settle := ProjectCutoverSettleRequest{RootID: e.rootID, TaskID: e.taskID, Side: ProjectCutoverSideProject, EffectID: "in-flight", Outcome: ProjectCutoverOutcomeResolved, EvidenceJSON: `{"receipt":"reconciled"}`}
	if _, err := co.SettleExecution(ctx, settle); err != nil {
		t.Fatal(err)
	}
	if _, err := co.RollbackToLegacy(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := e.applyLegacy("project-original", lcExecRunAction(0, "project delivered")); !errors.Is(err, ErrProjectCutoverClaimConflict) {
		t.Fatalf("project effect replay on legacy: %v", err)
	}
	if e.runCount() != 2 {
		t.Fatalf("rollback replay created run: %d", e.runCount())
	}
	e.transitionTo(ProjectCutoverSideProject)
	_, err = e.projectExecutor().Execute(ctx, action)
	if !errors.Is(err, ErrProjectCutoverClaimConflict) {
		t.Fatalf("rejoined original effect must not replay across generations: %v", err)
	}
	var runID, evidence string
	if err := e.store.db.QueryRowContext(ctx, `SELECT run_id, evidence_json FROM project_task_cutover_claims WHERE run_id=?`, receipt.RunID).Scan(&runID, &evidence); err != nil || runID != receipt.RunID || evidence != receipt.EvidenceJSON {
		t.Fatalf("original receipt changed: run=%q evidence=%q err=%v", runID, evidence, err)
	}
	if e.runCount() != 2 {
		t.Fatalf("rejoin replay created run: %d", e.runCount())
	}
}

// Compare typed values column by column, including NULLs and binary data.
func projectMigrationRows(t *testing.T, db *sql.DB, query string) [][]any {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var result [][]any
	for rows.Next() {
		values := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		result = append(result, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}
