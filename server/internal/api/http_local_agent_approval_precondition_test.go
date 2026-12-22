package api

import (
	"context"
	"net/http"
	"testing"

	"mindfs/server/internal/kanban"
)

func TestGatewayWorkflowPublishApprovalBindsDraftRevision(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceFixture(t)
	const wfID = "wf-precond"
	if _, err := f.svc.Workflows.CreateDraft(ctx, wfID, f.root.ID, "agent", kanban.WorkflowDefinition{
		Nodes: []kanban.WorkflowNode{{ID: "a", Name: "a", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "seed"}}},
	}); err != nil {
		t.Fatalf("create draft: %v", err)
	}
	target := "/local/api/agent/workflows/" + wfID + "/publish"
	if rec := f.do(t, http.MethodPost, target, f.chatTok, `{}`); rec.Code != http.StatusOK {
		t.Fatalf("first publish status = %d: %s", rec.Code, rec.Body.String())
	}
	draft, err := f.svc.Workflows.GetDraft(ctx, wfID)
	if err != nil {
		t.Fatalf("GetDraft: %v", err)
	}
	if rec := f.do(t, http.MethodPost, target, f.chatTok, `{}`); rec.Code != http.StatusAccepted {
		t.Fatalf("overwrite publish status = %d: %s", rec.Code, rec.Body.String())
	}
	call, ok := f.approvals.lastCall()
	if !ok {
		t.Fatal("overwrite approval was not created")
	}
	want := map[string]any{
		"workflow_id":         wfID,
		"scope":               kanban.WorkflowScopeProject,
		"base_draft_revision": draft.Revision,
	}
	for key, value := range want {
		if call.Precondition[key] != value {
			t.Fatalf("precondition[%q] = %#v, want %#v (all %#v)", key, call.Precondition[key], value, call.Precondition)
		}
	}
}

func TestGatewayGlobalWorkflowPublishApprovalBindsDraftRevision(t *testing.T) {
	ctx := context.Background()
	f := newGovernanceFixture(t)
	const wfID = "wf-global-precond"
	if _, err := f.svc.Workflows.CreateDraft(ctx, wfID, "", "agent", kanban.WorkflowDefinition{
		Nodes: []kanban.WorkflowNode{{ID: "a", Name: "a", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "seed"}}},
	}); err != nil {
		t.Fatalf("create draft: %v", err)
	}
	draft, err := f.svc.Workflows.GetDraft(ctx, wfID)
	if err != nil {
		t.Fatalf("GetDraft: %v", err)
	}
	rec := f.do(t, http.MethodPost, "/local/api/agent/workflows/"+wfID+"/publish", f.chatTok, `{}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("global publish status = %d: %s", rec.Code, rec.Body.String())
	}
	call, _ := f.approvals.lastCall()
	if call.Precondition["workflow_id"] != wfID ||
		call.Precondition["scope"] != kanban.WorkflowScopeGlobal ||
		call.Precondition["base_draft_revision"] != draft.Revision {
		t.Fatalf("global approval precondition = %#v", call.Precondition)
	}
}
