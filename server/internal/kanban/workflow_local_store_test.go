package kanban

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// 三个库必须落在同一目录的不同文件里，互不串写：worker 的本地草稿和镜像
// 都不能污染控制面 workflows.json。
func TestWorkflowStoreFileSeparatesStores(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	control := NewWorkflowStoreFile(dir, "workflows.json")
	local := NewWorkflowStoreFile(dir, "workflows.local.json")
	mirror := NewWorkflowStoreFile(dir, "workflows.mirror.json")

	if got, want := control.Path(), filepath.Join(dir, "workflows.json"); got != want {
		t.Fatalf("control path = %q, want %q", got, want)
	}
	if got, want := local.Path(), filepath.Join(dir, "workflows.local.json"); got != want {
		t.Fatalf("local path = %q, want %q", got, want)
	}
	if got, want := mirror.Path(), filepath.Join(dir, "workflows.mirror.json"); got != want {
		t.Fatalf("mirror path = %q, want %q", got, want)
	}

	graph := wfDef(wfNode("local-node", NodeKindAgent))
	if _, err := local.CreateDraft(ctx, "wf-local", "", "tester", graph); err != nil {
		t.Fatalf("local CreateDraft: %v", err)
	}
	if _, err := control.GetDraft(ctx, "wf-local"); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("control store must not see local draft, err = %v", err)
	}
	if _, err := mirror.GetDraft(ctx, "wf-local"); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("mirror store must not see local draft, err = %v", err)
	}
	if _, err := os.Stat(local.Path()); err != nil {
		t.Fatalf("local file missing: %v", err)
	}
	if _, err := os.Stat(control.Path()); !os.IsNotExist(err) {
		t.Fatalf("control file must stay untouched, stat err = %v", err)
	}
}

func TestWorkflowLocalDraftCRUD(t *testing.T) {
	ctx := context.Background()
	local := NewWorkflowStoreFile(t.TempDir(), "workflows.local.json")

	created, err := local.CreateDraft(ctx, "wf-local", "", "tester", wfDef(wfNode("a", NodeKindAgent)))
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if created.Revision != "r1" {
		t.Fatalf("create revision = %q, want r1", created.Revision)
	}

	draft, err := local.GetDraft(ctx, "wf-local")
	if err != nil {
		t.Fatalf("GetDraft: %v", err)
	}
	if draft.WorkflowID != "wf-local" {
		t.Fatalf("draft id = %q", draft.WorkflowID)
	}

	updated, err := local.UpdateDraft(ctx, "wf-local", "r1", "tester", wfDef(wfNode("b", NodeKindAgent)))
	if err != nil {
		t.Fatalf("UpdateDraft: %v", err)
	}
	if updated.Revision != "r2" {
		t.Fatalf("update revision = %q, want r2", updated.Revision)
	}

	drafts, err := local.ListDrafts(ctx)
	if err != nil {
		t.Fatalf("ListDrafts: %v", err)
	}
	if len(drafts) != 1 || drafts[0].WorkflowID != "wf-local" {
		t.Fatalf("drafts = %#v", drafts)
	}

	if err := local.DeleteWorkflow(ctx, "wf-local"); err != nil {
		t.Fatalf("DeleteWorkflow: %v", err)
	}
	if _, err := local.GetDraft(ctx, "wf-local"); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("draft still present after delete, err = %v", err)
	}
}

func TestWorkflowDefaultStorePathUnchanged(t *testing.T) {
	dir := t.TempDir()
	store := NewWorkflowStoreAt(dir)
	if got, want := store.Path(), filepath.Join(dir, "workflows.json"); got != want {
		t.Fatalf("default path = %q, want %q", got, want)
	}
}
