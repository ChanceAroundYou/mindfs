package mindfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLegacyMigrationDrillResumesAfterInterruptionWithoutDuplicates(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	errInterrupted := errors.New("simulated crash")
	phases := []string{
		legacyMigrationPhaseCopy,
		legacyMigrationPhaseSchema,
		legacyMigrationPhaseMap,
		legacyMigrationPhaseNodes,
		legacyMigrationPhaseTask,
		legacyMigrationPhaseMessages,
		legacyMigrationPhaseQuestions,
		legacyMigrationPhaseApprovals,
		legacyMigrationPhaseVerify,
	}
	for _, interruptedPhase := range phases {
		t.Run(interruptedPhase, func(t *testing.T) {
			t.Parallel()
			fx := buildLegacyMigrationFixture(t, now)
			workDir := filepath.Join(t.TempDir(), "drill-work")
			opts := LegacyMigrationDrillOptions{
				HistoricalTaskDBPath:     fx.TaskDBPath,
				HistoricalApprovalDBPath: fx.ApprovalDBPath,
				WorkDir:                  workDir,
				Now:                      now,
			}
			interrupted := false
			opts.AfterPhase = func(phase string) error {
				if !interrupted && phase == interruptedPhase {
					interrupted = true
					return errInterrupted
				}
				return nil
			}
			_, err := RunLegacyMigrationDrill(context.Background(), opts)
			if !errors.Is(err, errInterrupted) {
				t.Fatalf("first run error = %v, want simulated interruption", err)
			}

			workPath := filepath.Join(workDir, "mindfs-tasks.migrated.db")
			partialDB := openLegacyMigrationTestDB(t, workPath)
			assertPartial := func(wantFailed string, wantQueue, wantAsks, wantAudit int) {
				t.Helper()
				if got := legacyMigrationTestString(t, partialDB, `SELECT status FROM tasks WHERE id='task-failed'`); got != wantFailed {
					t.Fatalf("partial task-failed status = %q, want %q", got, wantFailed)
				}
				if legacyTableExists(context.Background(), partialDB, "message_queue") {
					if got := legacyMigrationTestCount(t, partialDB, `SELECT COUNT(*) FROM message_queue`); got != wantQueue {
						t.Fatalf("partial message_queue = %d, want %d", got, wantQueue)
					}
				} else if wantQueue != 0 {
					t.Fatalf("partial message_queue table missing, want %d", wantQueue)
				}
				if legacyTableExists(context.Background(), partialDB, "pending_asks") {
					if got := legacyMigrationTestCount(t, partialDB, `SELECT COUNT(*) FROM pending_asks`); got != wantAsks {
						t.Fatalf("partial pending_asks = %d, want %d", got, wantAsks)
					}
				} else if wantAsks != 0 {
					t.Fatalf("partial pending_asks table missing, want %d", wantAsks)
				}
				if legacyTableExists(context.Background(), partialDB, "legacy_migration_map") {
					if got := legacyMigrationTestCount(t, partialDB, `SELECT COUNT(*) FROM legacy_migration_map`); got != wantAudit {
						t.Fatalf("partial audit rows = %d, want %d", got, wantAudit)
					}
				} else if wantAudit != 0 {
					t.Fatalf("partial audit table missing, want %d", wantAudit)
				}
			}
			switch interruptedPhase {
			case legacyMigrationPhaseCopy, legacyMigrationPhaseSchema, legacyMigrationPhaseMap:
				assertPartial("fail", 0, 0, 0)
			case legacyMigrationPhaseNodes:
				assertPartial("fail", 0, 0, 9)
			case legacyMigrationPhaseTask:
				assertPartial(StatusCancelled, 0, 0, 17)
			case legacyMigrationPhaseMessages:
				assertPartial(StatusCancelled, 2, 0, 23)
			case legacyMigrationPhaseQuestions:
				assertPartial(StatusCancelled, 2, 5, 31)
			case legacyMigrationPhaseApprovals:
				assertPartial(StatusCancelled, 2, 11, 39)
			case legacyMigrationPhaseVerify:
				assertPartial(StatusCancelled, 2, 11, 39)
			}
			_ = partialDB.Close()

			opts.AfterPhase = nil
			report, err := RunLegacyMigrationDrill(context.Background(), opts)
			if err != nil {
				t.Fatalf("resume run failed: %v", err)
			}
			if !report.SourceUnchanged {
				t.Fatalf("source changed after resume: %+v", report)
			}
			assertStable := func(report LegacyMigrationDrillReport) {
				t.Helper()
				db := openLegacyMigrationTestDB(t, report.TaskWorkPath)
				defer db.Close()
				if got := legacyMigrationTestString(t, db, `SELECT status FROM tasks WHERE id='task-failed'`); got != StatusCancelled {
					t.Fatalf("task-failed status = %q", got)
				}
				if got := legacyMigrationTestString(t, db, `SELECT main_session_key FROM tasks WHERE id='task-unbound'`); got != "sess-old-unbound-router" {
					t.Fatalf("task-unbound main_session_key = %q", got)
				}
				if got := legacyMigrationTestCount(t, db, `SELECT COUNT(*) FROM message_queue`); got != 2 {
					t.Fatalf("message_queue = %d, want 2", got)
				}
				if got := legacyMigrationTestCount(t, db, `SELECT COUNT(*) FROM message_queue WHERE idempotency_key IN (?, ?)`,
					"node:act-legacy-node-msg", "comment:act-legacy-router-msg"); got != 2 {
					t.Fatalf("message_queue distinct idempotency keys = %d, want 2", got)
				}
				if got := legacyMigrationTestCount(t, db, `SELECT COUNT(*) FROM pending_asks`); got != 11 {
					t.Fatalf("pending_asks = %d, want 11", got)
				}
				if got := legacyMigrationTestCount(t, db, `SELECT COUNT(*) FROM pending_asks WHERE status='pending'`); got != 5 {
					t.Fatalf("open pending_asks = %d, want 5", got)
				}
				if got := legacyMigrationTestCount(t, db, `SELECT COUNT(*) FROM legacy_migration_map`); got != 39 {
					t.Fatalf("audit rows = %d, want 39", got)
				}
				if got := legacyMigrationTestCount(t, db, `SELECT COUNT(*) FROM workflow_node_runs`); got != 12 {
					t.Fatalf("workflow_node_runs = %d, want 12", got)
				}
				if got := legacyMigrationTestCount(t, db, `SELECT COUNT(*) FROM runflow_nodes`); got != 9 {
					t.Fatalf("runflow_nodes = %d, want 9", got)
				}
				if got := legacyMigrationTestCount(t, db, `SELECT COUNT(*) FROM task_activities`); got != 11 {
					t.Fatalf("task_activities = %d, want 11", got)
				}
				if got := legacyMigrationTestCount(t, db, `SELECT COUNT(*) FROM router_sessions`); got != 0 {
					t.Fatalf("router_sessions = %d, want 0", got)
				}
				if report.ApprovalCounts.Unsupported != 2 || report.ApprovalCounts.Invalidated != 4 ||
					report.ApprovalCounts.Expired != 1 || report.ApprovalCounts.OpenPending != 1 {
					t.Fatalf("approval counts changed on resume: %+v", report.ApprovalCounts)
				}
				if report.MultiAttemptNodeGroups != 3 || report.ProjectedNodeCount != 9 || report.AmbiguousNodeBindings != 1 {
					t.Fatalf("node projection summary changed on resume: %+v", report)
				}
				if report.QuestionCounts.Total != 8 || report.QuestionCounts.Migrated != 5 ||
					report.QuestionCounts.Open != 4 || report.QuestionCounts.Invalidated != 1 ||
					report.QuestionCounts.Skipped != 2 || report.QuestionCounts.Rejected != 1 {
					t.Fatalf("question counts changed on resume: %+v", report.QuestionCounts)
				}
			}
			assertStable(report)
			// Mainline workflow_node_runs.binding_version column must survive the
			// legacy harness cleanup and remain default-zero for old rows.
			workDB := openLegacyMigrationTestDB(t, report.TaskWorkPath)
			hasBinding, err := legacyTableHasColumn(context.Background(), workDB, "workflow_node_runs", "binding_version")
			if err != nil || !hasBinding {
				t.Fatalf("workflow_node_runs.binding_version present=%v err=%v", hasBinding, err)
			}
			if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM workflow_node_runs WHERE binding_version = 0`); got != 12 {
				t.Fatalf("binding_version default-zero rows = %d, want 12", got)
			}
			if err := workDB.Close(); err != nil {
				t.Fatalf("close work db: %v", err)
			}
			entriesBefore, err := os.ReadDir(workDir)
			if err != nil {
				t.Fatalf("read work dir: %v", err)
			}

			reportAgain, err := RunLegacyMigrationDrill(context.Background(), opts)
			if err != nil {
				t.Fatalf("second rerun failed: %v", err)
			}
			assertStable(reportAgain)
			entriesAfter, err := os.ReadDir(workDir)
			if err != nil {
				t.Fatalf("read work dir after rerun: %v", err)
			}
			beforeNames := make([]string, len(entriesBefore))
			for i, entry := range entriesBefore {
				beforeNames[i] = entry.Name()
			}
			afterNames := make([]string, len(entriesAfter))
			for i, entry := range entriesAfter {
				afterNames[i] = entry.Name()
			}
			if len(beforeNames) != len(afterNames) {
				t.Fatalf("work dir grew across rerun: before=%v after=%v", beforeNames, afterNames)
			}
			for i := range beforeNames {
				if beforeNames[i] != afterNames[i] {
					t.Fatalf("work dir changed across rerun: before=%v after=%v", beforeNames, afterNames)
				}
			}
		})
	}
}

func TestLegacyMigrationDrillRejectsUnsafeSourcesAndAllowsNoApprovalDB(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	workDir := filepath.Join(root, "work")
	ctx := context.Background()
	fx := buildLegacyMigrationFixture(t, now)
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir work dir: %v", err)
	}
	raw, err := os.ReadFile(fx.TaskDBPath)
	if err != nil {
		t.Fatalf("read fixture db: %v", err)
	}
	insideSource := filepath.Join(workDir, "inside.db")
	if err := os.WriteFile(insideSource, raw, 0o600); err != nil {
		t.Fatalf("write inside source: %v", err)
	}
	approvalRaw, err := os.ReadFile(fx.ApprovalDBPath)
	if err != nil {
		t.Fatalf("read fixture approval db: %v", err)
	}
	insideApproval := filepath.Join(workDir, "inside-approvals.db")
	if err := os.WriteFile(insideApproval, approvalRaw, 0o600); err != nil {
		t.Fatalf("write inside approval source: %v", err)
	}

	badCases := []struct {
		name string
		opts LegacyMigrationDrillOptions
	}{
		{"missing source", LegacyMigrationDrillOptions{WorkDir: workDir, Now: now}},
		{"missing workdir", LegacyMigrationDrillOptions{HistoricalTaskDBPath: fx.TaskDBPath, Now: now}},
		{"source directory", LegacyMigrationDrillOptions{HistoricalTaskDBPath: root, WorkDir: workDir, Now: now}},
		{"source inside workdir", LegacyMigrationDrillOptions{HistoricalTaskDBPath: insideSource, WorkDir: workDir, Now: now}},
		{"approval source inside workdir", LegacyMigrationDrillOptions{
			HistoricalTaskDBPath: fx.TaskDBPath, HistoricalApprovalDBPath: insideApproval, WorkDir: workDir, Now: now,
		}},
		{"missing approval source", LegacyMigrationDrillOptions{
			HistoricalTaskDBPath: fx.TaskDBPath, HistoricalApprovalDBPath: filepath.Join(root, "missing-approvals.db"), WorkDir: workDir, Now: now,
		}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := RunLegacyMigrationDrill(ctx, tc.opts); err == nil {
				t.Fatal("expected error")
			}
		})
	}

	noApprovalWorkDir := filepath.Join(root, "no-approval-work")
	trapDir := filepath.Join(root, "trap")
	t.Setenv("MINDFS_TASK_DB_DIR", trapDir)
	report, err := RunLegacyMigrationDrill(ctx, LegacyMigrationDrillOptions{
		HistoricalTaskDBPath: fx.TaskDBPath,
		WorkDir:              noApprovalWorkDir,
		Now:                  now,
	})
	if err != nil {
		t.Fatalf("no-approval drill failed: %v", err)
	}
	if report.ApprovalCounts != (LegacyApprovalMigrationCounts{}) || report.ApprovalSourcePath != "" ||
		report.ApprovalWorkPath != "" || report.ApprovalBackupPath != "" || !report.SourceUnchanged {
		t.Fatalf("unexpected report without approval DB: %+v", report)
	}
	workDB := openLegacyMigrationTestDB(t, report.TaskWorkPath)
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM pending_asks`); got != 5 {
		t.Fatalf("pending_asks = %d without approval DB, want 5 question asks", got)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM pending_asks WHERE kind='question'`); got != 5 {
		t.Fatalf("question pending_asks = %d without approval DB, want 5", got)
	}
	if got := legacyMigrationTestCount(t, workDB, `SELECT COUNT(*) FROM message_queue`); got != 2 {
		t.Fatalf("message_queue = %d without approval DB, want 2", got)
	}
	legacyMigrationAssertNoTrapWrites(t, trapDir)
}
