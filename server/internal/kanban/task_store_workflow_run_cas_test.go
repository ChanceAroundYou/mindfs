package kanban

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

// M-2（终审补修）：saveWorkflowRunTx 的 CAS 预检（SELECT revision）与 UPDATE 不是
// 原子的。SQLite WAL 下竞态通常表现为 BUSY，但换驱动可能静默 0 行 —— UPDATE 必须
// 检查 RowsAffected，0 行按冲突处理，绝不放行陈旧 revision 的写入。

type zeroRowsExec struct{}

func (zeroRowsExec) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return zeroRowsResult{}, nil
}

type zeroRowsResult struct{}

func (zeroRowsResult) LastInsertId() (int64, error) { return 0, nil }
func (zeroRowsResult) RowsAffected() (int64, error) { return 0, nil }

type failingExec struct{}

func (failingExec) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return nil, errors.New("boom")
}

func TestUpdateWorkflowRunRowTreatsZeroRowsAsConflict(t *testing.T) {
	store := &TaskStore{}
	run := &WorkflowRun{ID: "run-cas", Revision: 3}
	err := store.updateWorkflowRunRow(context.Background(), zeroRowsExec{}, run, "2026-12-18T00:00:00Z", "", "", "", "", "", "")
	if !errors.Is(err, ErrRunConflict) {
		t.Fatalf("err = %v, want ErrRunConflict", err)
	}
}

func TestUpdateWorkflowRunRowPropagatesExecError(t *testing.T) {
	store := &TaskStore{}
	run := &WorkflowRun{ID: "run-cas", Revision: 3}
	err := store.updateWorkflowRunRow(context.Background(), failingExec{}, run, "2026-12-18T00:00:00Z", "", "", "", "", "", "")
	if err == nil || err.Error() != "boom" {
		t.Fatalf("err = %v, want the exec error", err)
	}
}