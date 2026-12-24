package kanban

import (
	"context"
	"testing"
)

func lcTemplateSyncHistoryGraph(rootID, prompt string) WorkflowDefinition {
	return WorkflowDefinition{
		Nodes:  []WorkflowNode{{ID: "step", Name: "step", Kind: NodeKindAgent, Params: map[string]any{"prompt": prompt}}},
		RootID: rootID,
	}
}

func TestLCTemplateSyncHistorySnapshotsProtected(t *testing.T) {
	ctx := context.Background()
	store := NewWorkflowStoreAt(t.TempDir())
	w, err := store.SaveWorkflowTemplate(ctx, "", "", "历史流程", "author", lcTemplateSyncHistoryGraph("proj-a", "template v1"), nil, nil)
	if err != nil {
		t.Fatalf("SaveWorkflowTemplate new: %v", err)
	}
	graphV1 := lcTemplateSyncHistoryGraph("proj-a", "v1 prompt")
	draft, err := store.CreateDraft(ctx, w.ID, "proj-a", "author", graphV1)
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := store.PublishDraft(ctx, w.ID, draft.Revision, "author"); err != nil {
		t.Fatalf("PublishDraft v1: %v", err)
	}
	graphV2 := lcTemplateSyncHistoryGraph("proj-a", "v2 prompt")
	draft, err = store.UpdateDraft(ctx, w.ID, draft.Revision, "author", graphV2)
	if err != nil {
		t.Fatalf("UpdateDraft: %v", err)
	}
	if _, err := store.PublishDraft(ctx, w.ID, draft.Revision, "author"); err != nil {
		t.Fatalf("PublishDraft v2: %v", err)
	}
	v1Before, err := store.GetVersion(ctx, w.ID+":v1")
	if err != nil {
		t.Fatalf("GetVersion v1: %v", err)
	}
	// 原地保存模板推进 canonical revision，但不得删除或改写历史版本快照。
	updated, err := store.SaveWorkflowTemplate(ctx, w.ID, w.Revision, "历史流程", "author", lcTemplateSyncHistoryGraph("proj-a", "template v2"), nil, nil)
	if err != nil {
		t.Fatalf("SaveWorkflowTemplate update: %v", err)
	}
	if updated.Revision == w.Revision {
		t.Fatalf("canonical revision did not advance: %s -> %s", w.Revision, updated.Revision)
	}
	v1After, err := store.GetVersion(ctx, w.ID+":v1")
	if err != nil {
		t.Fatalf("GetVersion v1 after template edit: %v", err)
	}
	if WorkflowGraphHash(v1Before.Graph) != WorkflowGraphHash(v1After.Graph) ||
		v1After.Version != w.ID+":v1" || v1After.Revision != v1Before.Revision {
		t.Fatalf("historical version snapshot changed: before=%+v after=%+v", v1Before, v1After)
	}
	if versions := lcTemplateSyncVersions(t, store, w.ID); len(versions) != 2 {
		t.Fatalf("template edit dropped/added versions: %+v", versions)
	}
}
