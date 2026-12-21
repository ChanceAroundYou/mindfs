package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"mindfs/server/internal/kanban"
)

// 一个任务跑过多轮时，运行视图必须能看到每一轮（任务 #87 第 1 条）。
// 引擎只绑定最新一条非终态 Run，所以端点不能只回那一条：它要按 Run 分组返回
// 全部轮次（旧的在前），平铺的 node_runs 形状继续保留。
func TestRunflowNodesListReturnsEveryRound(t *testing.T) {
	ctx := context.Background()
	h, svc, rootID := workflowsHandler(t)
	doReq(t, h, http.MethodPost, "/api/workflows", `{"workflow_id":"wf2","author":"agent","graph":`+wfGraphJSON+`}`)
	doReq(t, h, http.MethodPost, "/api/workflows/wf2/publish", `{"confirmed_revision":"r1","published_by":"user"}`)
	detail, err := svc.CreateTask(ctx, kanban.CreateTaskInput{RootID: rootID, Input: ""})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	svc.SetWorkflowNodeRunner(&fakeWorkflowRunner{sessionKey: "session-round-1"})
	rec := doReq(t, h, http.MethodPost, "/api/tasks/"+detail.Task.ID+"/migrate-workflow", `{"root_id":"`+rootID+`","version":"wf2:v1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("migrate status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := svc.WaitRunflowIdle(ctx, rootID, detail.Task.ID); err != nil {
		t.Fatalf("wait idle: %v", err)
	}
	store, err := svc.TaskStoreForRoot(rootID)
	if err != nil {
		t.Fatalf("TaskStoreForRoot: %v", err)
	}
	engine, err := store.TaskEngine(ctx, detail.Task.ID)
	if err != nil || engine.RunflowID == "" {
		t.Fatalf("engine=%+v err=%v", engine, err)
	}

	// 第二轮：再落一条 Run + 节点行（生产里是又一条留言被 Router 派给了工作流）。
	round2 := &kanban.Runflow{
		ID:       engine.RunflowID + "-round2",
		TaskID:   detail.Task.ID,
		Revision: 1,
		Graph: kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{
			{ID: "a", Name: "a", Kind: kanban.NodeKindAgent},
		}},
	}
	if err := store.CreateRunflowAndSetEngine(ctx, round2); err != nil {
		t.Fatalf("create round2 run: %v", err)
	}
	if _, claimed, err := store.ClaimRunflowNode(ctx, kanban.RunflowNode{
		ID: "nr-round-2", RunID: round2.ID, NodeID: "a",
		Status: kanban.RunflowNodePending, SessionKey: "session-round-2",
	}); err != nil || !claimed {
		t.Fatalf("claim round2 node run: err=%v claimed=%v", err, claimed)
	}

	nodesPath := "/api/tasks/" + detail.Task.ID + "/runflow/nodes?root_id=" + rootID
	rec = doReq(t, h, http.MethodGet, nodesPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("node runs status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		RunflowNodes []kanban.RunflowNode `json:"node_runs"`
		Runs         []struct {
			ID             string               `json:"id"`
			Status         string               `json:"status"`
			RunflowNodes   []kanban.RunflowNode `json:"node_runs"`
			WorkflowID     string               `json:"workflow_id"`
			WorkflowName   string               `json:"workflow_name"`
			WorkflowSource string               `json:"workflow_source"`
		} `json:"runs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v body=%s", err, rec.Body.String())
	}
	if len(out.Runs) != 2 {
		t.Fatalf("runs = %d, want 2 (every round): %s", len(out.Runs), rec.Body.String())
	}
	if out.Runs[1].Status != "pending" {
		t.Fatalf("queued node must not count as running; got %q", out.Runs[1].Status)
	}
	if out.Runs[0].ID != engine.RunflowID || out.Runs[1].ID != round2.ID {
		t.Fatalf("runs order = %q,%q want oldest first", out.Runs[0].ID, out.Runs[1].ID)
	}
	// 运行视图表头需要知道「用了哪个工作流」：版本 id 要解析回 workflow_id/名字；
	// 没有版本的旧 Run 不能凭空编一个来源。
	if out.Runs[0].WorkflowID != "wf2" || out.Runs[0].WorkflowName != "wf2" || out.Runs[0].WorkflowSource != "published" {
		t.Fatalf("published run meta = %+v, want wf2/published", out.Runs[0])
	}
	if out.Runs[1].WorkflowID != "" || out.Runs[1].WorkflowName != "" || out.Runs[1].WorkflowSource != "" {
		t.Fatalf("legacy run meta = %+v, want empty", out.Runs[1])
	}
	if len(out.Runs[1].RunflowNodes) != 1 || out.Runs[1].RunflowNodes[0].SessionKey != "session-round-2" {
		t.Fatalf("round2 node runs = %+v", out.Runs[1].RunflowNodes)
	}
	// 线上字段名即新模型：runflow_id / graph_node_id；旧名不得再出现在响应里。
	rn := out.Runs[1].RunflowNodes[0]
	if rn.RunID != round2.ID || rn.NodeID != "a" {
		t.Fatalf("wire ids = runflow_id=%q graph_node_id=%q", rn.RunID, rn.NodeID)
	}
	for _, stale := range []string{`"run_id"`, `"node_run_id"`} {
		if strings.Contains(rec.Body.String(), stale) {
			t.Fatalf("response still carries old wire name %s: %s", stale, rec.Body.String())
		}
	}
	n, err := store.RunflowNodeByID(ctx, "nr-round-2")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.BeginRunflowNode(ctx, n, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishRunflowNode(ctx, n, kanban.RunflowNodeFail, nil, time.Now(), kanban.WorkflowEventNodeFailed, nil); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"another", "session-round-2"} {
		n, err = store.RunflowNodeByID(ctx, n.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.RebindWorkflowNodeSession(ctx, n, key); err != nil {
			t.Fatal(err)
		}
	}
	rec = doReq(t, h, http.MethodGet, nodesPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("history status=%d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"session_history":["another"]`) {
		t.Fatal("missing session history or current key duplicated")
	}
	if len(out.RunflowNodes) != 2 {
		t.Fatalf("flat node_runs = %d, want 2 (shape kept)", len(out.RunflowNodes))
	}
}

func TestRunflowNodeRetryEndpointReusesNode(t *testing.T) {
	h, svc, rootID := workflowsHandler(t)
	doReq(t, h, http.MethodPost, "/api/workflows", `{"workflow_id":"wf2","author":"agent","graph":`+wfGraphJSON+`}`)
	doReq(t, h, http.MethodPost, "/api/workflows/wf2/publish", `{"confirmed_revision":"r1","published_by":"user"}`)
	detail, err := svc.CreateTask(context.Background(), kanban.CreateTaskInput{RootID: rootID, Input: ""}) // empty to avoid triggering background activity goroutine
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	runner := &fakeWorkflowRunner{sessionKey: "session-retry", errs: []error{errors.New("first attempt failed")}}
	svc.SetWorkflowNodeRunner(runner)
	rec := doReq(t, h, http.MethodPost, "/api/tasks/"+detail.Task.ID+"/migrate-workflow", `{"root_id":"`+rootID+`","version":"wf2:v1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("migrate status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := svc.WaitRunflowIdle(context.Background(), rootID, detail.Task.ID); err != nil {
		t.Fatalf("wait idle: %v", err)
	}
	nodesPath := "/api/tasks/" + detail.Task.ID + "/runflow/nodes?root_id=" + rootID
	rec = doReq(t, h, http.MethodGet, nodesPath, "")
	var before struct {
		RunflowNodes []kanban.RunflowNode `json:"node_runs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &before); err != nil || len(before.RunflowNodes) != 1 || before.RunflowNodes[0].Status != kanban.RunflowNodeFail {
		t.Fatalf("pre-retry nodes=%s err=%v", rec.Body.String(), err)
	}
	original := before.RunflowNodes[0]

	retryPath := "/api/tasks/" + detail.Task.ID + "/runflow/nodes/" + url.PathEscape(original.ID) + "/retry"
	rec = doReq(t, h, http.MethodPost, retryPath, `{"root_id":"`+rootID+`","reason":"user_retry"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry status=%d body=%s", rec.Code, rec.Body.String())
	}
	var retried struct {
		RunflowNode kanban.RunflowNode `json:"node_run"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &retried); err != nil || retried.RunflowNode.ID != original.ID || retried.RunflowNode.Status != kanban.RunflowNodePending {
		t.Fatalf("retry must requeue the unique row in place: retried=%s err=%v", rec.Body.String(), err)
	}
	if err := svc.WaitRunflowIdle(context.Background(), rootID, detail.Task.ID); err != nil {
		t.Fatalf("wait retry: %v", err)
	}
	rec = doReq(t, h, http.MethodGet, nodesPath, "")
	var after struct {
		RunflowNodes []kanban.RunflowNode `json:"node_runs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &after); err != nil {
		t.Fatalf("decode nodes: %v", err)
	}
	if len(after.RunflowNodes) != 1 || after.RunflowNodes[0].ID != original.ID || after.RunflowNodes[0].Status != kanban.RunflowNodeSuccess || after.RunflowNodes[0].SessionKey != original.SessionKey {
		t.Fatalf("retry changed identity or failed: %+v", after.RunflowNodes)
	}
	// Success requires an explicit reopen.
	rec = doReq(t, h, http.MethodPost, "/api/tasks/"+detail.Task.ID+"/runflow/nodes/"+url.PathEscape(original.ID)+"/retry", `{"root_id":"`+rootID+`"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("retry success = %d want 409 body=%s", rec.Code, rec.Body.String())
	}
}

// D7: a migrated task's Complete/Fail must go through the workflow runtime, not
// only rewrite the task row. The run is frozen, and a gate that was waiting can
// no longer resurrect it through the approve endpoint.
