package kanban

import (
	"context"
	"testing"
)

func TestHasPublishedVersionsTracksDraftFirstPublish(t *testing.T) {
	ctx := context.Background()
	store := newWorkflowStore(t.TempDir())

	if _, err := store.CreateDraft(ctx, "wf-proj", "mindfs", "agent", wfDef(wfNode("a", NodeKindAgent))); err != nil {
		t.Fatalf("create draft: %v", err)
	}
	has, err := store.HasPublishedVersions(ctx, "wf-proj")
	if err != nil || has {
		t.Fatalf("draft-only must have no published versions: has=%v err=%v", has, err)
	}
	if exists, err := store.WorkflowExists(ctx, "wf-proj"); err != nil || !exists {
		t.Fatalf("draft must still exist: exists=%v err=%v", exists, err)
	}

	draft, err := store.GetDraft(ctx, "wf-proj")
	if err != nil {
		t.Fatalf("get draft: %v", err)
	}
	if _, err := store.PublishDraft(ctx, "wf-proj", draft.Revision, "agent"); err != nil {
		t.Fatalf("publish draft: %v", err)
	}
	has, err = store.HasPublishedVersions(ctx, "wf-proj")
	if err != nil || !has {
		t.Fatalf("published workflow must report a published version: has=%v err=%v", has, err)
	}
}
