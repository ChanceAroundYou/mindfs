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
