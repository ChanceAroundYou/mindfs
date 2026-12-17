package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/fs"
)

// 破坏性升级的数据口径（2026-12-17 Runflow 改造 Task 2）：迁移只新增不删除——
// 遗留 Draft/Version/Publish/tombstone 记录原样留在文件里作档案，可转换的记录
// 额外转成 Workflow；不可转换的保留原样并计数报告。迁移原子（写失败=文件不变）、
// 幂等（marker 防二次转换）、可重放（重启后重跑迁移结果一致）。

var migrationFixedTime = time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)

func legacyMigrationFixture() workflowFile {
	return workflowFile{
		Drafts: map[string]*WorkflowDraft{
			"wf1": {WorkflowID: "wf1", Revision: "r3", Graph: wfDef(wfNode("a", NodeKindAgent)),
				Parameters: []WorkflowParameter{{Name: "repo", Kind: "text", Value: "draft-repo"}},
				Author:     "alice", UpdatedAt: migrationFixedTime},
		},
		Versions: map[string]*WorkflowVersion{
			"wf2:v1": {Version: "wf2:v1", WorkflowID: "wf2", Revision: "r1", Graph: wfDef(wfNode("x", NodeKindAgent)), Author: "bob", PublishedAt: migrationFixedTime},
			"wf2:v2": {Version: "wf2:v2", WorkflowID: "wf2", Revision: "r2", Graph: wfDef(wfNode("x", NodeKindAgent), wfNode("y", NodeKindAgent)), Author: "bob", PublishedAt: migrationFixedTime.Add(time.Hour)},
			// 不可转换：没有来源 workflow id，保留原样并报告。
			"wf-broken:v1": {Version: "wf-broken:v1", Revision: "r1", Graph: wfDef(wfNode("z", NodeKindAgent)), Author: "carol", PublishedAt: migrationFixedTime},
		},
		Proposals: map[string]*WorkflowPublishProposal{
			"prop-1": {ID: "prop-1", WorkflowID: "wf1", Revision: "r2", Status: "pending", Proposer: "alice", CreatedAt: migrationFixedTime},
		},
		Meta: map[string]*WorkflowMeta{
			"wf2": {ID: "wf2", Name: "Deploy flow", AutoSelectEnabled: true},
		},
		NextSeq: map[string]int{"wf1": 3, "wf2": 2},
		Deleted: map[string]*WorkflowTombstone{
			"wf9": {ID: "wf9", DeletedAt: migrationFixedTime, DeletedBy: "root"},
		},
	}
}

func writeLegacyWorkflowFile(t *testing.T, dir string, f workflowFile) {
	t.Helper()
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		t.Fatalf("marshal legacy file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, defaultWorkflowFileName), b, 0o644); err != nil {
		t.Fatalf("write legacy file: %v", err)
	}
}

func readWorkflowFileRaw(t *testing.T, dir string) workflowFile {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, defaultWorkflowFileName))
	if err != nil {
		t.Fatalf("read workflow file: %v", err)
	}
	var f workflowFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatalf("unmarshal workflow file: %v", err)
	}
	return f
}

func TestWorkflowStoreMigrationConvertsLegacyRecords(t *testing.T) {
	dir := t.TempDir()
	writeLegacyWorkflowFile(t, dir, legacyMigrationFixture())
	store := newWorkflowStore(dir)
	ctx := context.Background()

	wf1, err := store.GetWorkflow(ctx, "wf1")
	if err != nil {
		t.Fatalf("get wf1: %v", err)
	}
	if wf1.ID != "wf1" || wf1.Revision != "r1" || wf1.Author != "alice" {
		t.Fatalf("wf1 = %#v", wf1)
	}
	if len(wf1.Graph.Nodes) != 1 || len(wf1.Parameters) != 1 || wf1.Parameters[0].Value != "draft-repo" {
		t.Fatalf("wf1 lost draft graph/parameters: %#v", wf1)
	}
	if wf1.Name != "wf1" {
		t.Fatalf("wf1 name should fall back to id: %#v", wf1)
	}

	wf2, err := store.GetWorkflow(ctx, "wf2")
	if err != nil {
		t.Fatalf("get wf2: %v", err)
	}
	if len(wf2.Graph.Nodes) != 2 || wf2.Name != "Deploy flow" || wf2.Author != "bob" {
		t.Fatalf("wf2 should take latest version + meta name: %#v", wf2)
	}

	f := readWorkflowFileRaw(t, dir)
	if f.SchemaVersion != canonicalWorkflowSchemaVersion {
		t.Fatalf("schema marker not set: %+v", f)
	}
	// 遗留记录原样保留作档案：迁移不物理删除任何数据。
	if len(f.Drafts) != 1 || len(f.Versions) != 3 || len(f.Proposals) != 1 || len(f.Deleted) != 1 {
		t.Fatalf("legacy records not preserved: drafts=%d versions=%d proposals=%d deleted=%d",
			len(f.Drafts), len(f.Versions), len(f.Proposals), len(f.Deleted))
	}
	if f.Meta["wf2"] == nil {
		t.Fatal("meta lost")
	}
}

func TestWorkflowStoreMigrationIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	writeLegacyWorkflowFile(t, dir, legacyMigrationFixture())
	first := newWorkflowStore(dir)
	ctx := context.Background()
	if _, err := first.GetWorkflow(ctx, "wf1"); err != nil {
		t.Fatalf("first migration: %v", err)
	}
	after := readWorkflowFileRaw(t, dir)

	second := newWorkflowStore(dir)
	if _, err := second.GetWorkflow(ctx, "wf1"); err != nil {
		t.Fatalf("second open: %v", err)
	}
	b2 := readWorkflowFileRaw(t, dir)
	if b2.SchemaVersion != after.SchemaVersion || len(b2.Workflows) != len(after.Workflows) {
		t.Fatalf("migration re-ran and changed state: %+v vs %+v", b2, after)
	}
	wf1, err := second.GetWorkflow(ctx, "wf1")
	if err != nil {
		t.Fatalf("get wf1 after reopen: %v", err)
	}
	if wf1.Revision != "r1" {
		t.Fatalf("idempotent migration bumped revision: %#v", wf1)
	}
}

func TestWorkflowStoreMigrationAtomicOnSaveFailure(t *testing.T) {
	dir := t.TempDir()
	writeLegacyWorkflowFile(t, dir, legacyMigrationFixture())
	before, err := os.ReadFile(filepath.Join(dir, defaultWorkflowFileName))
	if err != nil {
		t.Fatalf("read before: %v", err)
	}
	store := newWorkflowStore(dir)
	ctx := context.Background()
	store.failSave = func() error { return errors.New("injected save failure") }
	if _, err := store.GetWorkflow(ctx, "wf1"); err == nil {
		t.Fatal("migration should fail when save fails")
	}
	after, err := os.ReadFile(filepath.Join(dir, defaultWorkflowFileName))
	if err != nil {
		t.Fatalf("read after: %v", err)
	}
	if string(before) != string(after) {
		t.Fatal("failed migration modified the file; expected atomic no-op")
	}
	store.failSave = nil
	wf, err := store.GetWorkflow(ctx, "wf1")
	if err != nil {
		t.Fatalf("retry after clearing failure: %v", err)
	}
	if wf.Revision != "r1" {
		t.Fatalf("retried migration = %#v", wf)
	}
}

func TestWorkflowRunBackfillDerivesWorkflowID(t *testing.T) {
	root := fs.NewRootInfo("backfill-root", "backfill-root", t.TempDir())
	store, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("NewTaskStore: %v", err)
	}
	now := migrationFixedTime.Format(time.RFC3339Nano)
	legacy := []struct{ id, version string }{
		{"run-published", "wf1:v3"},
		{"run-draft", "wf2:draft-r2"},
		{"run-adhoc", "adhoc:abcd1234"},
		{"run-empty", ""},
	}
	for _, r := range legacy {
		if _, err := store.db.Exec(`INSERT INTO workflow_runs(id,task_id,version,revision,graph_json,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`,
			r.id, "task-1", r.version, 1, "{}", now, now); err != nil {
			t.Fatalf("insert %s: %v", r.id, err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	reopened, err := NewTaskStore(root)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	want := map[string]string{"run-published": "wf1", "run-draft": "wf2", "run-adhoc": "", "run-empty": ""}
	for id, wantID := range want {
		var got string
		if err := reopened.db.QueryRow(`SELECT workflow_id FROM workflow_runs WHERE id=?`, id).Scan(&got); err != nil {
			t.Fatalf("query %s: %v", id, err)
		}
		if got != wantID {
			t.Fatalf("%s workflow_id=%q, want %q", id, got, wantID)
		}
	}
}