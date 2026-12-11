package api

import (
	"context"
	"net/http"
	"os"
	"testing"

	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
)

func workflowStoresHandler(t *testing.T, role nodeinfo.Role) (http.Handler, *kanban.Service, string) {
	t.Helper()
	root := fs.NewRootInfo("root", "root", t.TempDir())
	svc := kanban.NewService(singleRootProviderT{root: root})
	svc.SetWriterGate(kanban.NewWriterGate())
	dir := t.TempDir()
	svc.Workflows = kanban.NewWorkflowStoreFile(dir, "workflows.json")
	svc.LocalWorkflows = kanban.NewWorkflowStoreFile(dir, "workflows.local.json")
	svc.MirrorWorkflows = kanban.NewWorkflowStoreFile(dir, "workflows.mirror.json")
	h := &HTTPHandler{
		AppContext: &AppContext{Kanban: svc},
		NodeRole:   role,
		NodeID:     "pc-wsl",
	}
	return h.Routes(), svc, dir
}

func seedWorkflowDraft(t *testing.T, store *kanban.WorkflowStore, id string) {
	t.Helper()
	graph := kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{
		ID: "seed", Name: "seed", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "seed"},
	}}}
	if _, err := store.CreateDraft(context.Background(), id, "", "seed", graph); err != nil {
		t.Fatalf("seed draft %s: %v", id, err)
	}
}

func workflowFileBytes(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// worker 改名只改本地草稿的元数据，控制面文件不变。
func TestWorkerWorkflowMetaUpdateWritesLocalStore(t *testing.T) {
	ctx := context.Background()
	h, svc, _ := workflowStoresHandler(t, nodeinfo.RoleWorker)
	seedWorkflowDraft(t, svc.LocalWorkflows, "worker-wf")
	seedWorkflowDraft(t, svc.Workflows, "control-wf")
	controlBefore := workflowFileBytes(t, svc.Workflows.Path())

	rec := doReq(t, h, http.MethodPut, "/api/workflows/worker-wf/meta", `{"name":"本地改名"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("worker meta update status=%d body=%s", rec.Code, rec.Body.String())
	}
	meta, err := svc.LocalWorkflows.GetMeta(ctx, "worker-wf")
	if err != nil {
		t.Fatalf("local meta missing: %v", err)
	}
	if meta.Name != "本地改名" {
		t.Fatalf("local meta name=%q", meta.Name)
	}
	if got := workflowFileBytes(t, svc.Workflows.Path()); got != controlBefore {
		t.Fatal("control store bytes changed on worker meta update")
	}
}

// worker 上的 POST/PUT/DELETE 只能改 workflows.local.json；控制面与镜像文件
// 必须逐字节不变。
func TestWorkerWorkflowCRUDWritesOnlyLocalStore(t *testing.T) {
	ctx := context.Background()
	h, svc, _ := workflowStoresHandler(t, nodeinfo.RoleWorker)
	seedWorkflowDraft(t, svc.Workflows, "control-wf")
	seedWorkflowDraft(t, svc.MirrorWorkflows, "mirror-wf")
	controlBefore := workflowFileBytes(t, svc.Workflows.Path())
	mirrorBefore := workflowFileBytes(t, svc.MirrorWorkflows.Path())

	body := `{"workflow_id":"worker-wf","author":"user","graph":` + wfGraphJSON + `}`
	if rec := doReq(t, h, http.MethodPost, "/api/workflows", body); rec.Code != http.StatusOK {
		t.Fatalf("worker create status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := svc.LocalWorkflows.GetDraft(ctx, "worker-wf"); err != nil {
		t.Fatalf("worker draft must land in local store: %v", err)
	}
	if _, err := svc.Workflows.GetDraft(ctx, "worker-wf"); err == nil {
		t.Fatal("worker draft must not land in control store")
	}

	put := `{"base_revision":"r1","author":"user","graph":` + wfGraphJSON + `}`
	if rec := doReq(t, h, http.MethodPut, "/api/workflows/worker-wf", put); rec.Code != http.StatusOK {
		t.Fatalf("worker update status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq(t, h, http.MethodDelete, "/api/workflows/worker-wf", ""); rec.Code != http.StatusOK {
		t.Fatalf("worker delete status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := svc.LocalWorkflows.GetDraft(ctx, "worker-wf"); err == nil {
		t.Fatal("worker delete must remove the local draft")
	}

	if got := workflowFileBytes(t, svc.Workflows.Path()); got != controlBefore {
		t.Fatalf("control store bytes changed on worker CRUD")
	}
	if got := workflowFileBytes(t, svc.MirrorWorkflows.Path()); got != mirrorBefore {
		t.Fatalf("mirror store bytes changed on worker CRUD")
	}
}

func TestControllerWorkflowCRUDWritesControlStore(t *testing.T) {
	ctx := context.Background()
	h, svc, _ := workflowStoresHandler(t, nodeinfo.RoleController)
	body := `{"workflow_id":"ctrl-wf","author":"user","graph":` + wfGraphJSON + `}`
	if rec := doReq(t, h, http.MethodPost, "/api/workflows", body); rec.Code != http.StatusOK {
		t.Fatalf("controller create status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := svc.Workflows.GetDraft(ctx, "ctrl-wf"); err != nil {
		t.Fatalf("controller draft must stay in control store: %v", err)
	}
	drafts, err := svc.LocalWorkflows.ListDrafts(ctx)
	if err != nil {
		t.Fatalf("ListDrafts(local): %v", err)
	}
	if len(drafts) != 0 {
		t.Fatalf("controller must not write local store, got %#v", drafts)
	}
}

// edge 不是 worker：它继续走控制面副本，不能被 worker 的本地工作区规则接管。
// /api/workflows 也必须仍然是控制面路径（交接冻结/降级继续按控制面写处理）。
func TestEdgeWorkflowCRUDKeepsControlStore(t *testing.T) {
	if !nodeinfo.IsControlPlane("/api/workflows") {
		t.Fatal("/api/workflows must stay a control-plane path for edge")
	}
	ctx := context.Background()
	h, svc, _ := workflowStoresHandler(t, nodeinfo.RoleEdge)
	body := `{"workflow_id":"edge-wf","author":"user","graph":` + wfGraphJSON + `}`
	if rec := doReq(t, h, http.MethodPost, "/api/workflows", body); rec.Code != http.StatusOK {
		t.Fatalf("edge create status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := svc.Workflows.GetDraft(ctx, "edge-wf"); err != nil {
		t.Fatalf("edge draft must stay in control store: %v", err)
	}
	if _, err := svc.LocalWorkflows.GetDraft(ctx, "edge-wf"); err == nil {
		t.Fatal("edge must not write the worker local store")
	}
}
