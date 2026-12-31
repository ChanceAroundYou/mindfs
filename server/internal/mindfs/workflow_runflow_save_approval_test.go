package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

// Runflow 另存 Workflow 的审批（2026-12-21 起锚点是统一 pending_asks：
// Router 只能发起 —— RequestWorkflowSave 把 Runflow 的 revision 与图摘要钉进
// 审批待办；决议只能由 CLI/UI 的人做（AnswerWorkflowPublishApproval）；批准原子
// 校验 revision 并恰好创建一个新 Workflow；批准后待办执行完成，重复批准被 CAS
// 拒绝；拒绝、撤销、revision 漂移都不产生定义。

func newRunflowSaveFixture(t *testing.T) (*TaskStore, *Service, Task, *WorkflowStore) {
	t.Helper()
	svc, store, run, _ := newRunflowEditFixture(t)
	workflows := NewWorkflowStoreAt(t.TempDir())
	svc.Workflows = workflows
	// 审批待办必须有归属用户；测试用固定 id。
	svc.SetApprovalUserProvider(func() string { return publishTestUser })
	task, err := store.GetTask(context.Background(), run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	return store, svc, task, workflows
}

func decodeSaveAsk(t *testing.T, ask PendingAsk) workflowPublishCard {
	t.Helper()
	card, err := workflowPublishCardFromPayload(ask.ActionPayload)
	if err != nil {
		t.Fatalf("decode ask %s: %v", ask.ID, err)
	}
	return card
}

func getPublishAsk(t *testing.T, store *TaskStore, id string) PendingAsk {
	t.Helper()
	ask, err := NewPendingAskStore(store.db).GetPendingAsk(context.Background(), id)
	if err != nil {
		t.Fatalf("GetPendingAsk(%s): %v", id, err)
	}
	return ask
}

func workflowCatalogCount(t *testing.T, store *WorkflowStore) int {
	t.Helper()
	b, err := os.ReadFile(store.Path())
	if err != nil {
		if os.IsNotExist(err) {
			return 0 // 控制面文件懒创建：没写过就是空目录。
		}
		t.Fatalf("read workflow file: %v", err)
	}
	var f workflowFile
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatalf("decode workflow file: %v", err)
	}
	return len(f.Workflows)
}

func TestRequestWorkflowSavePinsRevisionAndGraphDigest(t *testing.T) {
	store, svc, task, workflows := newRunflowSaveFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)
	run, err := store.RunflowForTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("RunflowForTask: %v", err)
	}

	if err := activity.RequestWorkflowSave(ctx, task, "dec-save-1", "", 0); err != nil {
		t.Fatalf("RequestWorkflowSave: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 || asks[0].Status != PendingAskStatusPending {
		t.Fatalf("asks = %d (status %v), want exactly 1 pending", len(asks), asks[0].Status)
	}
	card := decodeSaveAsk(t, asks[0])
	if card.Request.SourceRunID != run.ID {
		t.Fatalf("source run = %q, want %q", card.Request.SourceRunID, run.ID)
	}
	if card.Request.SourceRunRevision != run.Revision {
		t.Fatalf("source revision = %d, want %d", card.Request.SourceRunRevision, run.Revision)
	}
	if card.Request.SourceGraphHash == "" || card.Request.SourceGraphHash != WorkflowGraphHash(run.Graph) {
		t.Fatalf("source digest = %q, want %q", card.Request.SourceGraphHash, WorkflowGraphHash(run.Graph))
	}
	if n := workflowCatalogCount(t, workflows); n != 0 {
		t.Fatalf("request created %d workflows, want 0 (only approval may create)", n)
	}

	// 同一决策重放不再产生第二张待办（decision_id 去重幂等）。
	if err := activity.RequestWorkflowSave(ctx, task, "dec-save-1", "", 0); err != nil {
		t.Fatalf("replay RequestWorkflowSave: %v", err)
	}
	asks = publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("asks = %d, want 1 after replay", len(asks))
	}
	if asks[0].ID != workflowSaveAsAskID("dec-save-1") {
		t.Fatalf("replay ask id = %q, want %q", asks[0].ID, workflowSaveAsAskID("dec-save-1"))
	}
}

func TestRequestWorkflowSaveRejectsStaleExpectedRevision(t *testing.T) {
	store, svc, task, workflows := newRunflowSaveFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)
	run, err := store.RunflowForTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("RunflowForTask: %v", err)
	}

	err = activity.RequestWorkflowSave(ctx, task, "dec-save-stale", "", run.Revision+1)
	if !errors.Is(err, ErrRunConflict) {
		t.Fatalf("RequestWorkflowSave err = %v, want ErrRunConflict", err)
	}
	if asks := publishAsks(t, store, task.ID); len(asks) != 0 {
		t.Fatalf("stale request created %d asks, want 0", len(asks))
	}
	if n := workflowCatalogCount(t, workflows); n != 0 {
		t.Fatalf("stale request created %d workflows, want 0", n)
	}
}

func TestUserApprovalCreatesExactlyOneWorkflow(t *testing.T) {
	store, svc, task, workflows := newRunflowSaveFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)
	run, err := store.RunflowForTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("RunflowForTask: %v", err)
	}

	if err := activity.RequestWorkflowSave(ctx, task, "dec-save-ok", "", 0); err != nil {
		t.Fatalf("RequestWorkflowSave: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("asks = %d, want 1", len(asks))
	}
	decided, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, true, "", publishTestUser)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if decided.Status != PendingAskStatusExecuted {
		t.Fatalf("ask status = %q, want executed", decided.Status)
	}
	savedID, _ := decided.ExecutionResult["saved_workflow_id"].(string)
	if strings.TrimSpace(savedID) == "" {
		t.Fatal("approved ask records no saved workflow id")
	}
	if n := workflowCatalogCount(t, workflows); n != 1 {
		t.Fatalf("approval created %d workflows, want exactly 1", n)
	}
	wf, err := workflows.GetWorkflow(ctx, savedID)
	if err != nil {
		t.Fatalf("GetWorkflow(%s): %v", savedID, err)
	}
	if wf.Revision != "r1" {
		t.Fatalf("saved workflow revision = %q, want r1 (new definition, no inheritance)", wf.Revision)
	}
	if strings.TrimSpace(wf.Name) == "" {
		t.Fatal("saved workflow has no name")
	}
	if WorkflowGraphHash(wf.Graph) != WorkflowGraphHash(run.Graph) {
		t.Fatal("saved workflow graph differs from the approved runflow graph")
	}

	// 批准后重复批准被拒：只生效一次，不再创建。
	if _, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, true, "", publishTestUser); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("repeat approve err = %v, want ErrPendingAskNotOpen", err)
	}
	if n := workflowCatalogCount(t, workflows); n != 1 {
		t.Fatalf("repeat approve created %d workflows total, want still 1", n)
	}
}

func TestUserRejectionCreatesNoWorkflow(t *testing.T) {
	store, svc, task, workflows := newRunflowSaveFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)

	if err := activity.RequestWorkflowSave(ctx, task, "dec-save-reject", "", 0); err != nil {
		t.Fatalf("RequestWorkflowSave: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("asks = %d, want 1", len(asks))
	}
	decided, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, false, "", publishTestUser)
	if err != nil {
		t.Fatalf("reject: %v", err)
	}
	if decided.Status != PendingAskStatusRejected {
		t.Fatalf("ask status = %q, want rejected", decided.Status)
	}
	if n := workflowCatalogCount(t, workflows); n != 0 {
		t.Fatalf("rejected request created %d workflows, want 0", n)
	}
}

func TestRevokedSaveRequestCannotBeApproved(t *testing.T) {
	store, svc, task, workflows := newRunflowSaveFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)

	if err := activity.RequestWorkflowSave(ctx, task, "dec-save-revoke", "", 0); err != nil {
		t.Fatalf("RequestWorkflowSave: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("asks = %d, want 1", len(asks))
	}
	revoked, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, false, "", publishTestUser)
	if err != nil {
		t.Fatalf("reject: %v", err)
	}
	if revoked.Status != PendingAskStatusRejected {
		t.Fatalf("ask status = %q, want rejected", revoked.Status)
	}
	if _, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, true, "", publishTestUser); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("approve after reject err = %v, want ErrPendingAskNotOpen", err)
	}
	if n := workflowCatalogCount(t, workflows); n != 0 {
		t.Fatalf("rejected request created %d workflows, want 0", n)
	}
}

func TestApprovalFailsWhenRunflowRevisionMoved(t *testing.T) {
	store, svc, task, workflows := newRunflowSaveFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)

	if err := activity.RequestWorkflowSave(ctx, task, "dec-save-drift", "", 0); err != nil {
		t.Fatalf("RequestWorkflowSave: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("asks = %d, want 1", len(asks))
	}
	// 批准后、决议前 Runflow 被编辑：批准绑定的那一版失效。
	run, err := store.RunflowForTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("RunflowForTask: %v", err)
	}
	edited := cloneGraph(run.Graph)
	edited.Nodes[0].Params["prompt"] = "drifted"
	if err := store.EditRunflowGraph(ctx, run.ID, run.Revision, edited); err != nil {
		t.Fatalf("EditRunflowGraph: %v", err)
	}

	if _, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, true, "", publishTestUser); !errors.Is(err, ErrWorkflowPublishStale) {
		t.Fatalf("approve after drift err = %v, want ErrWorkflowPublishStale", err)
	}
	if n := workflowCatalogCount(t, workflows); n != 0 {
		t.Fatalf("stale approval created %d workflows, want 0", n)
	}
	stored := getPublishAsk(t, store, asks[0].ID)
	if stored.Status != PendingAskStatusFailed {
		t.Fatalf("ask status = %q, want failed", stored.Status)
	}
}

func TestRouterSurfaceHasNoApproveOperation(t *testing.T) {
	env := &routerToolEnv{}
	for _, spec := range env.tools() {
		for _, banned := range []string{"approve", "resolve", "decide", "reject"} {
			if strings.Contains(spec.Name, banned) && spec.Name != "router_request_approval" {
				t.Fatalf("router tool %q exposes %q — Router must not approve runflow saves", spec.Name, banned)
			}
		}
	}
	// 派发面同样没有批准动作：未知/批准类 kind 一律 unsupported。
	ctx := context.Background()
	_, svc, task, _ := newRunflowSaveFixture(t)
	activity := publishActivityService(t, svc, task.RootID)
	decision := &RouterDecision{ID: "dec-no-approve", TaskID: task.ID, RootID: task.RootID}
	for _, kind := range []RouterActionKind{"approve_workflow_publish", "resolve_workflow_publish", "approve_workflow_save", "reject_workflow_publish"} {
		err := activity.applyRouteActionKind(ctx, decision, task, nil, nil, RouterAction{Kind: kind})
		if err == nil || !strings.Contains(err.Error(), "unsupported action") {
			t.Fatalf("dispatch %q err = %v, want unsupported action", kind, err)
		}
	}
}

func TestSaveCardPinsSanitizedNestedTemplate(t *testing.T) {
	store, svc, task, _ := newRunflowSaveFixture(t)
	ctx := context.Background()
	run, err := store.RunflowForTask(ctx, task.ID)
	must(t, err, "run")
	inner := cloneGraph(run.Graph)
	inner.RootID = "source-root"
	inner.Nodes[0].Params["session_key"] = "source-session"
	inner.Nodes[0].Params["worktree_path"] = "source-worktree"
	run.Graph.Nodes = []WorkflowNode{{ID: "loop", Kind: NodeKindLoop, Params: map[string]any{"graph": inner, "session_key": "outer-session"}}}
	must(t, store.SaveRunflow(ctx, run), "save")
	activity := publishActivityService(t, svc, task.RootID)
	must(t, activity.RequestWorkflowSave(ctx, task, "nested-save", "nested", run.Revision), "request")
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("asks = %d, want 1", len(asks))
	}
	req := decodeSaveAsk(t, asks[0]).Request
	check := func(graph WorkflowDefinition) {
		t.Helper()
		sub, err := workflowLoopGraph(graph.Nodes[0])
		must(t, err, "inner")
		if graph.Nodes[0].Params["session_key"] != nil || sub.RootID != "" || sub.Nodes[0].Params["session_key"] != nil || sub.Nodes[0].Params["worktree_path"] != nil {
			t.Error("template carries source runtime bindings")
		}
	}
	check(req.Graph)
	graph, _, _ := workflowReuseTemplate(ctx, activity, task, run)
	check(graph)
	if WorkflowGraphHash(req.Graph) != WorkflowGraphHash(graph) {
		t.Error("approval preview differs from template")
	}
	if inner.Nodes[0].Params["session_key"] != "source-session" {
		t.Fatal("source changed")
	}
}
