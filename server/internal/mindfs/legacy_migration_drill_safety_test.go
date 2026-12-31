package mindfs

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func legacySafetyTestCopyFile(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
}

func TestLegacyMigrationDrillRejectsQueryPaths(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	fx := buildLegacyMigrationFixture(t, now)
	ctx := context.Background()
	root := t.TempDir()
	badDir := filepath.Join(root, "work?query")
	report, err := RunLegacyMigrationDrill(ctx, LegacyMigrationDrillOptions{
		HistoricalTaskDBPath:     fx.TaskDBPath,
		HistoricalApprovalDBPath: fx.ApprovalDBPath,
		WorkDir:                  badDir,
		Now:                      now,
	})
	if err == nil || !strings.Contains(err.Error(), "must not contain '?'") {
		t.Fatalf("work dir with ? should be rejected, report=%+v err=%v", report, err)
	}
	if _, statErr := os.Lstat(badDir); !os.IsNotExist(statErr) {
		t.Fatalf("rejected work dir should not be created: %v", statErr)
	}
	badTask := filepath.Join(root, "task?source.db")
	legacySafetyTestCopyFile(t, fx.TaskDBPath, badTask)
	workDir := filepath.Join(root, "work-task-query")
	_, err = RunLegacyMigrationDrill(ctx, LegacyMigrationDrillOptions{
		HistoricalTaskDBPath: badTask, HistoricalApprovalDBPath: fx.ApprovalDBPath, WorkDir: workDir, Now: now,
	})
	if err == nil || !strings.Contains(err.Error(), "must not contain '?'") {
		t.Fatalf("task source with ? should be rejected: %v", err)
	}
	badApproval := filepath.Join(root, "approval?source.db")
	legacySafetyTestCopyFile(t, fx.ApprovalDBPath, badApproval)
	_, err = RunLegacyMigrationDrill(ctx, LegacyMigrationDrillOptions{
		HistoricalTaskDBPath: fx.TaskDBPath, HistoricalApprovalDBPath: badApproval, WorkDir: workDir, Now: now,
	})
	if err == nil || !strings.Contains(err.Error(), "must not contain '?'") {
		t.Fatalf("approval source with ? should be rejected: %v", err)
	}
}

func TestLegacyMigrationDrillCopyRefusesExistingTargetsAndSidecars(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	fx := buildLegacyMigrationFixture(t, now)
	ctx := context.Background()
	root := t.TempDir()
	target := filepath.Join(root, "target.db")
	if err := os.WriteFile(target, []byte("sentinel-target"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := legacyCopySQLiteSnapshot(ctx, fx.TaskDBPath, target); err == nil ||
		!strings.Contains(err.Error(), "refusing to overwrite existing destination") {
		t.Fatalf("existing target should be rejected: %v", err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "sentinel-target" {
		t.Fatalf("existing target changed: %q err=%v", got, err)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		dest := filepath.Join(root, "sidecar"+suffix+".db")
		sidecar := dest + suffix
		if err := os.WriteFile(sidecar, []byte("sentinel"+suffix), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := legacyCopySQLiteSnapshot(ctx, fx.TaskDBPath, dest); err == nil ||
			!strings.Contains(err.Error(), "refusing to overwrite existing destination") {
			t.Fatalf("existing %s should be rejected: %v", suffix, err)
		}
		if got, err := os.ReadFile(sidecar); err != nil || string(got) != "sentinel"+suffix {
			t.Fatalf("sidecar %s changed: %q err=%v", suffix, got, err)
		}
		if _, statErr := os.Lstat(dest); !os.IsNotExist(statErr) {
			t.Fatalf("dest %s should not be created: %v", dest, statErr)
		}
	}
}

func TestLegacyMigrationDrillRejectsLinkedExistingCopies(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	fx := buildLegacyMigrationFixture(t, now)
	ctx := context.Background()
	source := fx.TaskDBPath
	sourceHash, err := legacyFileSHA256(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, backup, work string)
		needle  string
	}{
		{"backup-symlink-source", func(t *testing.T, backup, work string) {
			if err := os.Symlink(source, backup); err != nil {
				t.Fatal(err)
			}
		}, "symlink"},
		{"backup-hardlink-source", func(t *testing.T, backup, work string) {
			if err := os.Link(source, backup); err != nil {
				t.Fatal(err)
			}
		}, "hard-linked to source"},
		{"work-hardlink-backup", func(t *testing.T, backup, work string) {
			if err := legacyCopySQLiteSnapshot(ctx, source, backup); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(backup, work); err != nil {
				t.Fatal(err)
			}
		}, "hard-linked to backup"},
		{"work-symlink-backup", func(t *testing.T, backup, work string) {
			if err := legacyCopySQLiteSnapshot(ctx, source, backup); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(backup, work); err != nil {
				t.Fatal(err)
			}
		}, "symlink"},
		{"work-sidecar-symlink-source", func(t *testing.T, backup, work string) {
			if err := legacyCopySQLiteSnapshot(ctx, source, backup); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(source, work+"-wal"); err != nil {
				t.Fatal(err)
			}
		}, "symlink"},
		{"work-hardlink-backup-sidecar", func(t *testing.T, backup, work string) {
			if err := legacyCopySQLiteSnapshot(ctx, source, backup); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(backup+"-wal", []byte("backup-wal"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(backup+"-wal", work); err != nil {
				t.Fatal(err)
			}
		}, "hard-linked to backup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			backup := filepath.Join(root, "mindfs-tasks.backup.db")
			work := filepath.Join(root, "mindfs-tasks.migrated.db")
			tc.prepare(t, backup, work)
			err := legacyEnsureDrillCopy(ctx, source, backup, work)
			if err == nil || !strings.Contains(err.Error(), tc.needle) {
				t.Fatalf("expected error containing %q, got %v", tc.needle, err)
			}
			if got, hashErr := legacyFileSHA256(source); hashErr != nil || got != sourceHash {
				t.Fatalf("source changed after rejected copy: hash=%s err=%v", got, hashErr)
			}
		})
	}
}

func TestLegacyMigrationDrillRejectsDifferentSourceReusingWorkDir(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	fxA := buildLegacyMigrationFixture(t, now)
	fxB := buildLegacyMigrationFixture(t, now.Add(time.Hour))
	ctx := context.Background()
	workDir := filepath.Join(t.TempDir(), "drill-work")
	optsA := LegacyMigrationDrillOptions{
		HistoricalTaskDBPath: fxA.TaskDBPath, HistoricalApprovalDBPath: fxA.ApprovalDBPath,
		WorkDir: workDir, Now: now,
	}
	if _, err := RunLegacyMigrationDrill(ctx, optsA); err != nil {
		t.Fatalf("first drill failed: %v", err)
	}
	workPath := filepath.Join(workDir, "mindfs-tasks.migrated.db")
	workHashBefore, err := legacyFileSHA256(workPath)
	if err != nil {
		t.Fatal(err)
	}
	sourceBHashBefore, err := legacyFileSHA256(fxB.TaskDBPath)
	if err != nil {
		t.Fatal(err)
	}
	optsB := LegacyMigrationDrillOptions{
		HistoricalTaskDBPath: fxB.TaskDBPath, HistoricalApprovalDBPath: fxB.ApprovalDBPath,
		WorkDir: workDir, Now: now.Add(time.Hour),
	}
	_, err = RunLegacyMigrationDrill(ctx, optsB)
	if err == nil || !strings.Contains(err.Error(), "different source") {
		t.Fatalf("different source reusing work dir should be rejected: %v", err)
	}
	if got, hashErr := legacyFileSHA256(workPath); hashErr != nil || got != workHashBefore {
		t.Fatalf("existing work copy changed: hash=%s err=%v", got, hashErr)
	}
	if got, hashErr := legacyFileSHA256(fxB.TaskDBPath); hashErr != nil || got != sourceBHashBefore {
		t.Fatalf("source B changed: hash=%s err=%v", got, hashErr)
	}
	// Same task source but a different approval source must also be rejected on reuse.
	workDirApproval := filepath.Join(t.TempDir(), "drill-work-approval")
	if _, err := RunLegacyMigrationDrill(ctx, LegacyMigrationDrillOptions{
		HistoricalTaskDBPath: fxA.TaskDBPath, HistoricalApprovalDBPath: fxA.ApprovalDBPath,
		WorkDir: workDirApproval, Now: now,
	}); err != nil {
		t.Fatalf("approval first drill failed: %v", err)
	}
	_, err = RunLegacyMigrationDrill(ctx, LegacyMigrationDrillOptions{
		HistoricalTaskDBPath: fxA.TaskDBPath, HistoricalApprovalDBPath: fxB.ApprovalDBPath,
		WorkDir: workDirApproval, Now: now,
	})
	if err == nil || !strings.Contains(err.Error(), "different source") {
		t.Fatalf("different approval source reusing work dir should be rejected: %v", err)
	}
}

func TestLegacyMigrationDrillUsesReadOnlySourceConnection(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	fx := buildLegacyMigrationFixture(t, now)
	dsn, err := legacyReadOnlySQLiteDSN(fx.TaskDBPath)
	if err != nil || !strings.HasPrefix(dsn, "file:") || !strings.Contains(dsn, "mode=ro") {
		t.Fatalf("read-only DSN mismatch: %q err=%v", dsn, err)
	}
	db, err := legacyOpenSQLiteReadOnly(fx.TaskDBPath)
	if err != nil {
		t.Fatalf("open read-only: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE should_fail (id INTEGER)`); err == nil {
		db.Close()
		t.Fatal("read-only source connection accepted a write")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fx.TaskDBPath, 0o444); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(fx.TaskDBPath, 0o644)
	dest := filepath.Join(t.TempDir(), "snapshot.db")
	if err := legacyCopySQLiteSnapshot(context.Background(), fx.TaskDBPath, dest); err != nil {
		t.Fatalf("snapshot from read-only source failed: %v", err)
	}
	if info, err := os.Stat(dest); err != nil || info.Size() == 0 {
		t.Fatalf("snapshot dest invalid: info=%v err=%v", info, err)
	}
}
