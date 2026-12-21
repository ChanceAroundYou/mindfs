package api

import (
	"context"
	"net/http"
	"testing"

	"mindfs/server/internal/kanban"
)

// Workflow 契约的保存端点：原地保存走 CAS（陈旧 base_revision 显式冲突并回报
// 权威修订号），另存为新派生全新 ID 的 r1，源 Workflow 不被触碰；未知保存
// 模式显式拒绝而不是静默回落。inspect 读的是 Workflow 契约本体。
func TestWorkflowSaveEndpointInPlaceAndSaveAs(t *testing.T) {
	h, svc, _ := workflowsHandler(t)
	ctx := context.Background()
	wf, err := svc.Workflows.SaveWorkflow(ctx, "", "", "edit target", "tester", kanban.WorkflowDefinition{
		Nodes: []kanban.WorkflowNode{{ID: "a", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "do"}}},
	})
	if err != nil {
		t.Fatalf("save seed workflow: %v", err)
	}
	inPlace := `{"base_revision":"r1","name":"edited","author":"tester","save_mode":"in_place","graph":{"nodes":[{"id":"a","kind":"agent","params":{"prompt":"edited"}}]}}`
	rec := doReq(t, h, http.MethodPost, "/api/workflows/"+wf.ID+"/save", inPlace)
	if rec.Code != http.StatusOK {
		t.Fatalf("in-place save status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeBody(t, rec)["workflow"].(map[string]any)["revision"]; got != "r2" {
		t.Fatalf("in-place revision = %v, want r2", got)
	}

	rec = doReq(t, h, http.MethodPost, "/api/workflows/"+wf.ID+"/save", inPlace)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale save status=%d body=%s", rec.Code, rec.Body.String())
	}
	if cur := decodeBody(t, rec)["current_revision"]; cur != "r2" {
		t.Fatalf("stale save current_revision = %v, want r2 (%s)", cur, rec.Body.String())
	}

	rec = doReq(t, h, http.MethodPost, "/api/workflows/"+wf.ID+"/save",
		`{"name":"copy","author":"tester","save_mode":"as_new","graph":{"nodes":[{"id":"a","kind":"agent","params":{"prompt":"do"}}]}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("save-as status=%d body=%s", rec.Code, rec.Body.String())
	}
	derived := decodeBody(t, rec)["workflow"].(map[string]any)
	if derived["id"] == wf.ID || derived["revision"] != "r1" {
		t.Fatalf("save-as derived = %+v, want new id at r1", derived)
	}
	src, err := svc.Workflows.GetWorkflow(ctx, wf.ID)
	if err != nil || src.Revision != "r2" || src.Name != "edited" {
		t.Fatalf("source after save-as = %+v (%v), want r2 'edited' untouched", src, err)
	}

	rec = doReq(t, h, http.MethodPost, "/api/workflows/"+wf.ID+"/save", `{"base_revision":"r2","save_mode":"bogus"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bogus save_mode status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = doReq(t, h, http.MethodGet, "/api/workflows/"+wf.ID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("inspect status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeBody(t, rec)["workflow"].(map[string]any)["revision"]; got != "r2" {
		t.Fatalf("inspected revision = %v, want r2", got)
	}
	rec = doReq(t, h, http.MethodGet, "/api/workflows/no-such-workflow", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing inspect status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// Runflow 编辑：成功回报新修订号；已完成节点及其依赖不可变（显式拒绝）；
// 陈旧修订号冲突并回报当前值；编辑运行图绝不触碰 Workflow 定义。
func TestRunflowEditReturnsRevisionAndProtectsCompletedNodes(t *testing.T) {
	h, svc, rootID := workflowsHandler(t)
	ctx := context.Background()
	detail, err := svc.CreateTask(ctx, kanban.CreateTaskInput{RootID: rootID})
	if err != nil {
		t.Fatal(err)
	}
	store, err := svc.TaskStoreForRoot(rootID)
	if err != nil {
		t.Fatal(err)
	}
	wf, err := svc.Workflows.SaveWorkflow(ctx, "", "", "run source", "tester", kanban.WorkflowDefinition{
		Nodes: []kanban.WorkflowNode{
			{ID: "a", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "do"}},
			{ID: "b", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "next"}},
		},
		Edges: []kanban.WorkflowEdge{{From: "a", To: "b"}},
	})
	if err != nil {
		t.Fatalf("save source workflow: %v", err)
	}
	run := &kanban.Runflow{
		ID: "run-edit", TaskID: detail.Task.ID, Revision: 1, WorkflowID: wf.ID,
		Graph: kanban.WorkflowDefinition{
			Nodes: []kanban.WorkflowNode{
				{ID: "a", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "do"}},
				{ID: "b", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "next"}},
			},
			Edges: []kanban.WorkflowEdge{{From: "a", To: "b"}},
		},
		NodeStates:     map[string]string{"a": kanban.RunflowNodeSuccess},
		NodeOutputs:    map[string]map[string]any{"a": {"done": true}},
		SelectedRoutes: map[string]string{}, LoopState: map[string]*kanban.LoopState{}, LoopExitExpr: map[string]string{},
	}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateTaskStatus(ctx, detail.Task.ID, kanban.StatusPending, false); err != nil {
		t.Fatal(err)
	}
	base := "/api/tasks/" + detail.Task.ID + "/runflow?root_id=" + rootID

	rec := doReq(t, h, http.MethodPut, base, `{"revision":1,"graph":{"nodes":[{"id":"a","kind":"agent","params":{"prompt":"changed"}}],"edges":[]}}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("completed-node edit status=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = doReq(t, h, http.MethodPut, base, `{"revision":1,"graph":{"nodes":[{"id":"a","kind":"agent","params":{"prompt":"do"}},{"id":"b","kind":"agent","params":{"prompt":"rewritten"}}],"edges":[{"from":"a","to":"b"}]}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("unfinished-node edit status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeBody(t, rec)["revision"]; got != float64(2) {
		t.Fatalf("edit revision = %v, want 2 (%s)", got, rec.Body.String())
	}

	// 编辑会唤醒后台 driver，可能同步推进节点并再增修订号；等 driver 空闲后
	// 以存储里的权威修订号核对 stale 冲突回报，避免竞态断言写死 2。
	if err := svc.WaitRunflowIdle(ctx, rootID, detail.Task.ID); err != nil {
		t.Fatalf("WaitRunflowIdle: %v", err)
	}
	current, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatalf("reload runflow: %v", err)
	}
	rec = doReq(t, h, http.MethodPut, base, `{"revision":1,"graph":{"nodes":[{"id":"a","kind":"agent","params":{"prompt":"do"}},{"id":"b","kind":"agent","params":{"prompt":"rewritten"}}],"edges":[{"from":"a","to":"b"}]}}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale runflow edit status=%d body=%s", rec.Code, rec.Body.String())
	}
	if cur := decodeBody(t, rec)["current_revision"]; cur != float64(current.Revision) {
		t.Fatalf("stale runflow current_revision = %v, want %d (%s)", cur, current.Revision, rec.Body.String())
	}

	src, err := svc.Workflows.GetWorkflow(ctx, wf.ID)
	if err != nil || src.Revision != "r1" {
		t.Fatalf("workflow after runflow edit = %+v (%v), want untouched r1", src, err)
	}
}
