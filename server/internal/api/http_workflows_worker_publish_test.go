package api

import (
	"context"
	"net/http"
	"testing"

	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
)

type fakeWorkflowRelay struct {
	published controlsync.WorkflowPublishRequest
	version   kanban.WorkflowVersion
	err       error
}

func (f *fakeWorkflowRelay) Publish(_ context.Context, req controlsync.WorkflowPublishRequest) (kanban.WorkflowVersion, error) {
	f.published = req
	if f.err != nil {
		return kanban.WorkflowVersion{}, f.err
	}
	return f.version, nil
}

func (f *fakeWorkflowRelay) Delete(context.Context, controlsync.WorkflowDeleteRequest) error {
	return nil
}

func workerPublishHandler(t *testing.T, relay WorkflowRelayClient) (*HTTPHandler, *kanban.Service) {
	t.Helper()
	root := fs.NewRootInfo("root", "root", t.TempDir())
	svc := kanban.NewService(singleRootProviderT{root: root})
	dir := t.TempDir()
	svc.Workflows = kanban.NewWorkflowStoreFile(dir, "workflows.json")
	svc.LocalWorkflows = kanban.NewWorkflowStoreFile(dir, "workflows.local.json")
	svc.MirrorWorkflows = kanban.NewWorkflowStoreFile(dir, "workflows.mirror.json")
	h := &HTTPHandler{
		AppContext: &AppContext{Kanban: svc, WorkflowRelay: relay},
		NodeRole:   nodeinfo.RoleWorker,
		NodeID:     "pc-wsl",
	}
	return h, svc
}

func TestWorkerPublishCallsRelayInsteadOfControlStore(t *testing.T) {
	ctx := context.Background()
	graph := kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{
		ID: "a", Name: "a", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "seed"},
	}}}
	relay := &fakeWorkflowRelay{version: kanban.WorkflowVersion{
		Version: "worker-wf:v1", WorkflowID: "worker-wf", Revision: "r1",
		Graph: graph, PublishedBy: "node:wsl-1",
	}}
	h, svc := workerPublishHandler(t, relay)
	seedWorkflowDraft(t, svc.LocalWorkflows, "worker-wf")
	draft, err := svc.LocalWorkflows.GetDraft(ctx, "worker-wf")
	if err != nil {
		t.Fatalf("local draft: %v", err)
	}
	controlBefore := workflowFileBytes(t, svc.Workflows.Path())

	rec := doReq(t, h.Routes(), http.MethodPost, "/api/workflows/worker-wf/publish", `{"confirmed_revision":"`+draft.Revision+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("worker publish = %d body=%s", rec.Code, rec.Body.String())
	}
	if relay.published.WorkflowID != "worker-wf" {
		t.Fatalf("relay got workflow_id=%q", relay.published.WorkflowID)
	}
	if relay.published.RequestID == "" {
		t.Fatal("relay request_id must be non-empty for idempotent retry")
	}
	if relay.published.Graph.Nodes[0].ID != "seed" {
		t.Fatalf("relay graph = %+v", relay.published.Graph.Nodes)
	}
	if got := workflowFileBytes(t, svc.Workflows.Path()); got != controlBefore {
		t.Fatal("worker publish wrote the control-plane store directly")
	}
	if _, err := svc.MirrorWorkflows.GetVersion(ctx, "worker-wf:v1"); err != nil {
		t.Fatalf("published version missing from mirror: %v", err)
	}
}

func TestWorkerPublishWithoutRelayFailsClosed(t *testing.T) {
	h, svc := workerPublishHandler(t, nil)
	seedWorkflowDraft(t, svc.LocalWorkflows, "worker-wf")
	draft, err := svc.LocalWorkflows.GetDraft(context.Background(), "worker-wf")
	if err != nil {
		t.Fatalf("local draft: %v", err)
	}
	rec := doReq(t, h.Routes(), http.MethodPost, "/api/workflows/worker-wf/publish", `{"confirmed_revision":"`+draft.Revision+`"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("publish without relay = %d, want 503 body=%s", rec.Code, rec.Body.String())
	}
}

func TestWorkerPublishStaleRevisionConflicts(t *testing.T) {
	h, svc := workerPublishHandler(t, &fakeWorkflowRelay{})
	seedWorkflowDraft(t, svc.LocalWorkflows, "worker-wf")
	rec := doReq(t, h.Routes(), http.MethodPost, "/api/workflows/worker-wf/publish", `{"confirmed_revision":"r-old"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale publish = %d, want 409 body=%s", rec.Code, rec.Body.String())
	}
}
