package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"mindfs/server/internal/kanban"
)

// Run 图编辑成功必须唤醒 driver：新增的未触发节点在 run 已静默后仍要被调度。
func TestRunflowEditWakesDriverForAddedNode(t *testing.T) {
	h, svc, rootID := workflowsHandler(t)
	doReq(t, h, http.MethodPost, "/api/workflows", `{"workflow_id":"wf-wake","author":"agent","graph":`+wfGraphJSON+`}`)
	doReq(t, h, http.MethodPost, "/api/workflows/wf-wake/publish", `{"confirmed_revision":"r1","published_by":"user"}`)
	detail, err := svc.CreateTask(context.Background(), kanban.CreateTaskInput{RootID: rootID, Input: ""})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	svc.SetWorkflowNodeRunner(&fakeWorkflowRunner{sessionKey: "session-wake"})
	rec := doReq(t, h, http.MethodPost, "/api/tasks/"+detail.Task.ID+"/migrate-workflow", `{"root_id":"`+rootID+`","version":"wf-wake:v1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("migrate status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := svc.WaitRunflowIdle(context.Background(), rootID, detail.Task.ID); err != nil {
		t.Fatalf("wait idle: %v", err)
	}

	store, err := svc.TaskStoreForRoot(rootID)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	engine, err := store.TaskEngine(context.Background(), detail.Task.ID)
	if err != nil || engine.RunflowID == "" {
		t.Fatalf("engine=%+v err=%v", engine, err)
	}
	run, err := store.RunflowByID(context.Background(), engine.RunflowID)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	// 让任务重新处于 running，否则 driver 会因终态直接返回。
	if err := store.UpdateTaskStatus(context.Background(), detail.Task.ID, kanban.StatusRunning, false); err != nil {
		t.Fatalf("status: %v", err)
	}
	graph := run.Graph
	graph.Nodes = append(graph.Nodes, kanban.WorkflowNode{
		ID: "b", Name: "added", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": "added later"},
	})
	body, err := json.Marshal(map[string]any{"revision": run.Revision, "graph": graph})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	path := "/api/tasks/" + detail.Task.ID + "/runflow?root_id=" + rootID
	rec = doReq(t, h, http.MethodPut, path, string(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("edit status=%d body=%s", rec.Code, rec.Body.String())
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		runs, err := store.ListRunflowNodes(context.Background(), engine.RunflowID)
		if err == nil {
			for _, nr := range runs {
				if nr.NodeID == "b" {
					return
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("added node b was never scheduled after run edit: runs=%+v err=%v", runs, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// 冲突响应要带上当前 revision，前端才能直接改 CAS 重试。
func TestRunflowEditConflictReportsCurrentRevision(t *testing.T) {
	h, svc, rootID := workflowsHandler(t)
	doReq(t, h, http.MethodPost, "/api/workflows", `{"workflow_id":"wf-conflict","author":"agent","graph":`+wfGraphJSON+`}`)
	doReq(t, h, http.MethodPost, "/api/workflows/wf-conflict/publish", `{"confirmed_revision":"r1","published_by":"user"}`)
	detail, err := svc.CreateTask(context.Background(), kanban.CreateTaskInput{RootID: rootID, Input: ""})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	svc.SetWorkflowNodeRunner(&fakeWorkflowRunner{sessionKey: "session-conflict"})
	doReq(t, h, http.MethodPost, "/api/tasks/"+detail.Task.ID+"/migrate-workflow", `{"root_id":"`+rootID+`","version":"wf-conflict:v1"}`)
	if err := svc.WaitRunflowIdle(context.Background(), rootID, detail.Task.ID); err != nil {
		t.Fatalf("wait idle: %v", err)
	}
	store, err := svc.TaskStoreForRoot(rootID)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	engine, err := store.TaskEngine(context.Background(), detail.Task.ID)
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	run, err := store.RunflowByID(context.Background(), engine.RunflowID)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	body, _ := json.Marshal(map[string]any{"revision": 999, "graph": run.Graph})
	path := "/api/tasks/" + detail.Task.ID + "/runflow?root_id=" + rootID
	rec := doReq(t, h, http.MethodPut, path, string(body))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		CurrentRevision int `json:"current_revision"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v body=%s", err, rec.Body.String())
	}
	if payload.CurrentRevision != run.Revision {
		t.Fatalf("current_revision=%d want %d body=%s", payload.CurrentRevision, run.Revision, rec.Body.String())
	}

	// 旧路由已退出：/workflow-run 前缀不再注册，GET/PUT 都打不到 handler。
	rec = doReq(t, h, http.MethodGet, "/api/tasks/"+detail.Task.ID+"/workflow-run?root_id="+rootID, "")
	if rec.Code == http.StatusOK || rec.Code == http.StatusConflict {
		t.Fatalf("old /workflow-run route still served: status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doReq(t, h, http.MethodPut, "/api/tasks/"+detail.Task.ID+"/workflow-run?root_id="+rootID, string(body))
	if rec.Code == http.StatusOK || rec.Code == http.StatusConflict {
		t.Fatalf("old /workflow-run route still served: status=%d body=%s", rec.Code, rec.Body.String())
	}
}
