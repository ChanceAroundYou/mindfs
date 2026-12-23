package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"mindfs/server/internal/kanban"
)

func TestRunflowNodeSessionHTTPUnbindAndRestoreHistory(t *testing.T) {
	ctx := context.Background()
	h, svc, rootID := workflowsHandler(t)
	detail, err := svc.CreateTask(ctx, kanban.CreateTaskInput{RootID: rootID, Input: ""})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	store, err := svc.TaskStoreForRoot(rootID)
	if err != nil {
		t.Fatalf("TaskStoreForRoot: %v", err)
	}
	run := &kanban.Runflow{
		ID: "rf-node-session-http", TaskID: detail.Task.ID, Revision: 1,
		Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{{ID: "a", Name: "a", Kind: kanban.NodeKindAgent}}},
	}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatalf("CreateRunflowAndSetEngine: %v", err)
	}
	node, claimed, err := store.ClaimRunflowNode(ctx, kanban.RunflowNode{
		ID: "nrs-http", RunID: run.ID, NodeID: "a",
		Status: kanban.RunflowNodePending, SessionKey: "sess-old",
	})
	if err != nil || !claimed {
		t.Fatalf("ClaimRunflowNode claimed=%v err=%v", claimed, err)
	}
	if err := store.BeginRunflowNode(ctx, node, time.Now()); err != nil {
		t.Fatalf("BeginRunflowNode: %v", err)
	}
	if err := store.FinishRunflowNode(ctx, node, kanban.RunflowNodeFail, nil, time.Now(), kanban.WorkflowEventNodeFailed, nil); err != nil {
		t.Fatalf("FinishRunflowNode: %v", err)
	}
	path := "/api/tasks/" + detail.Task.ID + "/runflow/nodes/a/session?root_id=" + rootID
	rec := doReq(t, h, http.MethodPost, path, `{"operation":"unbind","reason":"用户解绑"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("unbind status=%d body=%s", rec.Code, rec.Body.String())
	}
	updated, err := store.RunflowNodeByID(ctx, node.ID)
	if err != nil {
		t.Fatalf("RunflowNodeByID: %v", err)
	}
	if updated.SessionKey != "" || updated.BindingVersion != node.BindingVersion+1 {
		t.Fatalf("after unbind session=%q binding=%d", updated.SessionKey, updated.BindingVersion)
	}
	nodes, err := store.WorkflowNodesWithHistory(ctx, run.ID)
	if err != nil {
		t.Fatalf("WorkflowNodesWithHistory: %v", err)
	}
	if len(nodes) != 1 || len(nodes[0].SessionSwitchHistory) != 1 ||
		nodes[0].SessionSwitchHistory[0].SessionKey != "sess-old" ||
		nodes[0].SessionSwitchHistory[0].Reason != "用户解绑" {
		t.Fatalf("switch history = %+v", nodes)
	}
	rec = doReq(t, h, http.MethodPost, path, `{"operation":"restore_history","session_key":"sess-old","reason":"恢复"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("restore status=%d body=%s", rec.Code, rec.Body.String())
	}
	restored, err := store.RunflowNodeByID(ctx, node.ID)
	if err != nil || restored.SessionKey != "sess-old" {
		t.Fatalf("after restore session=%q err=%v", restored.SessionKey, err)
	}
}

func TestRunflowNodeSessionHTTPRejectsInvalidOperation(t *testing.T) {
	h, svc, rootID := workflowsHandler(t)
	detail, err := svc.CreateTask(context.Background(), kanban.CreateTaskInput{RootID: rootID, Input: ""})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	path := "/api/tasks/" + detail.Task.ID + "/runflow/nodes/a/session?root_id=" + rootID
	rec := doReq(t, h, http.MethodPost, path, `{"operation":"bogus"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid op status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestRunflowNodeSessionSettingsPreserveBinding(t *testing.T) {
	ctx := context.Background()
	h, svc, root := workflowsHandler(t)
	detail, err := svc.CreateTask(ctx, kanban.CreateTaskInput{RootID: root})
	if err != nil {
		t.Fatal(err)
	}
	store, err := svc.TaskStoreForRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	run := &kanban.Runflow{ID: "r-settings", TaskID: detail.Task.ID, Revision: 1, Graph: kanban.WorkflowDefinition{
		Nodes: []kanban.WorkflowNode{{ID: "a", Name: "a", Kind: kanban.NodeKindAgent, Params: map[string]any{"agent": "claude", "prompt": "before"}}}}}
	prior := *run
	prior.ID = "earlier"
	if err := store.CreateRunflowAndSetEngine(ctx, &prior); err != nil {
		t.Fatal(err)
	}
	old, ok, err := store.ClaimRunflowNode(ctx, kanban.RunflowNode{ID: "prior-node", RunID: prior.ID, NodeID: "a", SessionKey: "prior-key", Status: kanban.RunflowNodePending})
	if err != nil || !ok {
		t.Fatal(err)
	}
	if err := store.RebindWorkflowNodeSessionForRouter(ctx, old, "earlier-key", "", true); err != nil {
		t.Fatal(err)
	}
	old, err = store.RunflowNodeByID(ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.BeginRunflowNode(ctx, old, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishRunflowNode(ctx, old, kanban.RunflowNodeSuccess, nil, time.Now(), kanban.WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	other, err := svc.CreateTask(ctx, kanban.CreateTaskInput{RootID: root})
	if err != nil {
		t.Fatal(err)
	}
	outside := *run
	outside.ID = "another-task"
	outside.TaskID = other.Task.ID
	if err := store.CreateRunflowAndSetEngine(ctx, &outside); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetRunflowSessionKey(ctx, outside.ID, "outside"); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateRunflowAndSetEngine(ctx, run); err != nil {
		t.Fatal(err)
	}
	row, ok, err := store.ClaimRunflowNode(ctx, kanban.RunflowNode{ID: "n-settings", RunID: run.ID, NodeID: "a", SessionKey: "keep", Status: kanban.RunflowNodePending})
	if err != nil || !ok {
		t.Fatal(err)
	}
	if err := store.BeginRunflowNode(ctx, row, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishRunflowNode(ctx, row, kanban.RunflowNodeSuccess, nil, time.Now(), kanban.WorkflowEventNodeSucceeded, nil); err != nil {
		t.Fatal(err)
	}
	base := "/api/tasks/" + detail.Task.ID + "/runflow/nodes/a/"
	check := func(method, path, body string, code int) {
		t.Helper()
		rec := doReq(t, h, method, base+path+"?root_id="+root, body)
		if rec.Code != code {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	check("PATCH", "settings", `{"run_id":"r-settings","revision":1,"agent":"codex","model":"default"}`, 200)
	check("PATCH", "settings", `{"run_id":"r-settings","revision":1,"prompt":"stale"}`, 409)
	check("PATCH", "settings", `{"run_id":"r-settings","revision":2,"prompt":"after"}`, 200)
	updated, err := store.RunflowByID(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	params := updated.Graph.Nodes[0].Params
	if params["prompt"] != "after" || params["agent"] != "codex" {
		t.Fatal(params)
	}
	check("POST", "session", `{"run_id":"r-settings","operation":"bind","session_key":"outside"}`, 409)
	check("POST", "session", `{"run_id":"wrong","operation":"unbind"}`, 409)
	current, err := store.RunflowNodeByID(ctx, row.ID)
	if err != nil || current.SessionKey != "keep" || current.Status != kanban.RunflowNodeSuccess || current.BindingVersion != row.BindingVersion {
		t.Fatalf("%+v %v", current, err)
	}
	check("POST", "session", `{"run_id":"r-settings","operation":"unbind"}`, 200)
	check("POST", "session", `{"run_id":"r-settings","operation":"restore_history","session_key":"keep"}`, 200)
	check("POST", "session", `{"run_id":"r-settings","operation":"bind","session_key":"earlier-key"}`, 200)
	check("POST", "session", `{"run_id":"r-settings","operation":"bind","session_key":"prior-key"}`, 200)
	current, err = store.RunflowNodeByID(ctx, row.ID)
	if err != nil || current.SessionKey != "prior-key" {
		t.Fatalf("%+v %v", current, err)
	}
}
