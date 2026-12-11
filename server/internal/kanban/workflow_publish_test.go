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

func TestWorkflowPublishNeedsApprovalDraftFirst(t *testing.T) {
	ctx := context.Background()
	store := newWorkflowStore(t.TempDir())

	if _, err := store.CreateDraft(ctx, "wf-proj", "mindfs", "agent", wfDef(wfNode("a", NodeKindAgent))); err != nil {
		t.Fatalf("create draft: %v", err)
	}

	// Project scope, draft only → first publish is free.
	needs, err := workflowPublishNeedsApproval(ctx, store, WorkflowPublishRequest{WorkflowID: "wf-proj", Scope: WorkflowScopeProject})
	if err != nil {
		t.Fatalf("needs approval: %v", err)
	}
	if needs {
		t.Fatal("project draft-first publish must not require approval")
	}

	// Publishing the draft turns the workflow into an overwrite.
	draft, err := store.GetDraft(ctx, "wf-proj")
	if err != nil {
		t.Fatalf("get draft: %v", err)
	}
	if _, err := store.PublishDraft(ctx, "wf-proj", draft.Revision, "agent"); err != nil {
		t.Fatalf("publish draft: %v", err)
	}
	needs, err = workflowPublishNeedsApproval(ctx, store, WorkflowPublishRequest{WorkflowID: "wf-proj", Scope: WorkflowScopeProject})
	if err != nil {
		t.Fatalf("needs approval after publish: %v", err)
	}
	if needs {
		t.Fatal("republishing must also publish directly without approval")
	}
}

// 用户裁定（2026-12-12）：彻底去掉 workflow 发布审批。任何 scope、任何已有版本
// 都直接发布，不再落待批准卡。
func TestWorkflowPublishNeedsApprovalGlobalNeverNeedsApproval(t *testing.T) {
	ctx := context.Background()
	store := newWorkflowStore(t.TempDir())
	if _, err := store.CreateDraft(ctx, "wf-global", "", "agent", wfDef(wfNode("a", NodeKindAgent))); err != nil {
		t.Fatalf("create draft: %v", err)
	}
	needs, err := workflowPublishNeedsApproval(ctx, store, WorkflowPublishRequest{WorkflowID: "wf-global", Scope: WorkflowScopeGlobal})
	if err != nil {
		t.Fatalf("needs approval: %v", err)
	}
	if needs {
		t.Fatal("global scope must publish directly without approval")
	}
}
