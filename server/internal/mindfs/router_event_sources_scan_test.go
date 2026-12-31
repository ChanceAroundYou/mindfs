package mindfs

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// dumpRouterEventTables 抓取权威表的逐行内容（不含 router_events 本身）。
func dumpRouterEventTables(t *testing.T, db *sql.DB) string {
	t.Helper()
	var b strings.Builder
	for _, table := range []string{"tasks", "task_execution_engines", "runflows", "runflow_nodes", "task_activities", "runflow_events"} {
		rows, err := db.Query(`SELECT * FROM ` + table + ` ORDER BY rowid`)
		if err != nil {
			t.Fatalf("dump %s: %v", table, err)
		}
		cols, _ := rows.Columns()
		fmt.Fprintf(&b, "%s:%s\n", table, strings.Join(cols, ","))
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatalf("scan %s: %v", table, err)
			}
			fmt.Fprintf(&b, "%v\n", vals)
		}
		rows.Close()
	}
	return b.String()
}

// 行为 8：扫描不改 Task/Run/RunflowNode/Activity；旧 Run 迟到事件照实记录自身 run_id。
func TestRouterEventSourcesScanDoesNotRewriteState(t *testing.T) {
	f := newRouterEventFixture(t)
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	f.addRun(t, "task-1", "run-old", WorkflowTriggeredByUser, map[string]string{"agent-1": RunflowNodeFail})
	f.markOwned(t, "task-1", "run-old", "decision-old")
	f.setTaskStatus(t, "task-1", StatusCancelled)
	if err := f.store.ReopenTask(t.Context(), "task-1"); err != nil {
		t.Fatal(err)
	}
	f.addRun(t, "task-1", "run-new", WorkflowTriggeredByUser, map[string]string{"agent-1": RunflowNodeRunning})
	f.markOwned(t, "task-1", "run-new", "decision-new")
	f.setTaskStatus(t, "task-1", StatusRunning)
	f.addRunflowNode(t, RunflowNode{ID: "run-new:agent-1::0:1", RunID: "run-new", NodeID: "agent-1",
		Status: RunflowNodeRunning, SessionKey: "sess-new", StartedAt: now.Add(-time.Minute)})

	before := dumpRouterEventTables(t, f.store.db)
	res := f.scan(t, now)
	after := dumpRouterEventTables(t, f.store.db)
	if before != after {
		t.Fatalf("scan rewrote authoritative state:\nBEFORE:\n%s\nAFTER:\n%s", before, after)
	}
	if len(res.Produced) != 1 || res.Produced[0].Kind != RouterEventRunFailed || res.Produced[0].RunID != "run-old" {
		t.Fatalf("produced = %+v, want run_failed for run-old", res.Produced)
	}
	if task := f.task(t, "task-1"); task.Status != StatusRunning {
		t.Fatalf("task status = %q, scan must not overwrite the new turn", task.Status)
	}
}

// 行为 9：取消不产 run_settled；暂停任务不因扫描复活或改状态。
func TestRouterEventSourcesCancelAndPauseProduceNoSettlement(t *testing.T) {
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	cancelled := newRouterEventFixture(t)
	cancelled.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"agent-1": RunflowNodeCancelled})
	cancelled.markOwned(t, "task-1", "run-1", "decision-1")
	cancelled.setTaskStatus(t, "task-1", StatusCancelled)
	if res := cancelled.scan(t, now); len(res.Produced) != 0 {
		t.Fatalf("cancelled run produced %+v, want none", res.Produced)
	}

	paused := newRouterEventFixture(t)
	paused.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"agent-1": RunflowNodeRunning})
	paused.markOwned(t, "task-1", "run-1", "decision-1")
	paused.setTaskStatus(t, "task-1", StatusPending)
	if res := paused.scan(t, now); len(res.Produced) != 0 {
		t.Fatalf("paused run produced %+v, want none", res.Produced)
	}
	if task := paused.task(t, "task-1"); task.Status != StatusPending {
		t.Fatalf("paused task status = %q, scan must not revive it", task.Status)
	}
}

// 行为 10（回归）：迁移重复执行不改事件行；再次扫描零新增。
func TestRouterEventSourcesMigrationRerunKeepsEvents(t *testing.T) {
	f := newRouterEventFixture(t)
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	f.addRun(t, "task-1", "run-1", WorkflowTriggeredByUser, map[string]string{"agent-1": RunflowNodeSuccess})
	f.markOwned(t, "task-1", "run-1", "decision-1")
	f.setTaskStatus(t, "task-1", StatusSuccess)
	if res := f.scan(t, now); len(res.Produced) != 1 {
		t.Fatalf("produced = %d, want 1", len(res.Produced))
	}
	if err := migrateRouterEventTable(f.store.db); err != nil {
		t.Fatalf("migration rerun: %v", err)
	}
	if res := f.scan(t, now); len(res.Produced) != 0 {
		t.Fatalf("scan after migration rerun produced %d, want 0", len(res.Produced))
	}
	if rows := f.list(t, "task-1"); len(rows) != 1 || rows[0].Kind != RouterEventRunSettled {
		t.Fatalf("rows after migration rerun = %+v", rows)
	}
}
