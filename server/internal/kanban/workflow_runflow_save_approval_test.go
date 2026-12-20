package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

// Runflow 另存 Workflow 的审批（Runflow 改造 2026-12-17 任务 7）：
// Router 只能发起（RequestWorkflowSave 把 Runflow 的 revision 与图摘要钉进待批准卡），
// 决议只能由 CLI/UI 的人来做；批准原子校验 revision 并恰好创建一个新 Workflow；
// 同一请求重复批准幂等；拒绝、撤销、revision 漂移都不产生定义。

func newRunflowSaveFixture(t *testing.T) (*TaskStore, *Service, Task, *WorkflowStore) {
	t.Helper()
	svc, store, run, _ := newRunflowEditFixture(t)
	workflows := NewWorkflowStoreAt(t.TempDir())
	svc.Workflows = workflows
	task, err := store.GetTask(context.Background(), run.TaskID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	return store, svc, task, workflows
}

func decodeSaveCard(t *testing.T, act TaskActivity) workflowPublishCard {
	t.Helper()
	var card workflowPublishCard
	if err := json.Unmarshal([]byte(act.PayloadJSON), &card); err != nil {
		t.Fatalf("decode card %s: %v", act.ID, err)
	}
	return card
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
	run, err := store.WorkflowRunForTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("WorkflowRunForTask: %v", err)
	}

	act, err := activity.RequestWorkflowSave(ctx, task, "dec-save-1", "", 0)
	if err != nil {
		t.Fatalf("RequestWorkflowSave: %v", err)
	}
	if act.Type != ActivityTypeWorkflowPublish || act.Status != ActivityStatusWaitingUser {
		t.Fatalf("card = %s/%s, want workflow_publish/waiting_user", act.Type, act.Status)
	}
	card := decodeSaveCard(t, act)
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

	// 同一决策重放不再产生第二张卡（InsertOrIgnore 幂等）。
	again, err := activity.RequestWorkflowSave(ctx, task, "dec-save-1", "", 0)
	if err != nil {
		t.Fatalf("replay RequestWorkflowSave: %v", err)
	}
	if again.ID != act.ID {
		t.Fatalf("replay created %q, want same card %q", again.ID, act.ID)
	}
	cards := publishCards(t, store, task.ID)
	if len(cards) != 1 {
		t.Fatalf("cards = %d, want 1", len(cards))
	}
}

func TestRequestWorkflowSaveRejectsStaleExpectedRevision(t *testing.T) {
	store, svc, task, workflows := newRunflowSaveFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)
	run, err := store.WorkflowRunForTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("WorkflowRunForTask: %v", err)
	}

	_, err = activity.RequestWorkflowSave(ctx, task, "dec-save-stale", "", run.Revision+1)
	if !errors.Is(err, ErrRunConflict) {
		t.Fatalf("RequestWorkflowSave err = %v, want ErrRunConflict", err)
	}
	if cards := publishCards(t, store, task.ID); len(cards) != 0 {
		t.Fatalf("stale request created %d cards, want 0", len(cards))
	}
	if n := workflowCatalogCount(t, workflows); n != 0 {
		t.Fatalf("stale request created %d workflows, want 0", n)
	}
}

func TestUserApprovalCreatesExactlyOneWorkflowAndIsIdempotent(t *testing.T) {
	store, svc, task, workflows := newRunflowSaveFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)
	run, err := store.WorkflowRunForTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("WorkflowRunForTask: %v", err)
	}

	act, err := activity.RequestWorkflowSave(ctx, task, "dec-save-ok", "", 0)
	if err != nil {
		t.Fatalf("RequestWorkflowSave: %v", err)
	}
	decided, err := svc.ResolveWorkflowPublish(ctx, task.RootID, task.ID, act.ID, "approve", "")
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if decided.Status != ActivityStatusCompleted {
		t.Fatalf("card status = %q, want completed", decided.Status)
	}
	card := decodeSaveCard(t, decided)
	if card.Request.SavedWorkflowID == "" {
		t.Fatal("approved card records no saved workflow id")
	}
	if n := workflowCatalogCount(t, workflows); n != 1 {
		t.Fatalf("approval created %d workflows, want exactly 1", n)
	}
	wf, err := workflows.GetWorkflow(ctx, card.Request.SavedWorkflowID)
	if err != nil {
		t.Fatalf("GetWorkflow(%s): %v", card.Request.SavedWorkflowID, err)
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

	// 同一请求重复批准幂等：不再创建，返回同一张卡与同一个 Workflow。
	again, err := svc.ResolveWorkflowPublish(ctx, task.RootID, task.ID, act.ID, "approve", "")
	if err != nil {
		t.Fatalf("repeat approve: %v", err)
	}
	if again.ID != act.ID {
		t.Fatalf("repeat approve returned %q, want %q", again.ID, act.ID)
	}
	if n := workflowCatalogCount(t, workflows); n != 1 {
		t.Fatalf("repeat approve created %d workflows total, want still 1", n)
	}
}

func TestUserRejectionCreatesNoWorkflow(t *testing.T) {
	_, svc, task, workflows := newRunflowSaveFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)

	act, err := activity.RequestWorkflowSave(ctx, task, "dec-save-reject", "", 0)
	if err != nil {
		t.Fatalf("RequestWorkflowSave: %v", err)
	}
	decided, err := svc.ResolveWorkflowPublish(ctx, task.RootID, task.ID, act.ID, "reject", "不要了")
	if err != nil {
		t.Fatalf("reject: %v", err)
	}
	if decided.Status != ActivityStatusCancelled {
		t.Fatalf("card status = %q, want cancelled", decided.Status)
	}
	if n := workflowCatalogCount(t, workflows); n != 0 {
		t.Fatalf("rejection created %d workflows, want 0", n)
	}
}

func TestRevokedSaveRequestCannotBeApproved(t *testing.T) {
	_, svc, task, workflows := newRunflowSaveFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)

	act, err := activity.RequestWorkflowSave(ctx, task, "dec-save-revoke", "", 0)
	if err != nil {
		t.Fatalf("RequestWorkflowSave: %v", err)
	}
	revoked, err := svc.ResolveWorkflowPublish(ctx, task.RootID, task.ID, act.ID, "revoke", "")
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if revoked.Status != ActivityStatusCancelled {
		t.Fatalf("card status = %q, want cancelled", revoked.Status)
	}
	if _, err := svc.ResolveWorkflowPublish(ctx, task.RootID, task.ID, act.ID, "approve", ""); !errors.Is(err, ErrWorkflowPublishDecided) {
		t.Fatalf("approve after revoke err = %v, want ErrWorkflowPublishDecided", err)
	}
	if n := workflowCatalogCount(t, workflows); n != 0 {
		t.Fatalf("revoked request created %d workflows, want 0", n)
	}
}

func TestApprovalFailsWhenRunflowRevisionMoved(t *testing.T) {
	store, svc, task, workflows := newRunflowSaveFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)

	act, err := activity.RequestWorkflowSave(ctx, task, "dec-save-drift", "", 0)
	if err != nil {
		t.Fatalf("RequestWorkflowSave: %v", err)
	}
	// 批准后、决议前 Runflow 被编辑：批准绑定的那一版失效。
	run, err := store.WorkflowRunForTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("WorkflowRunForTask: %v", err)
	}
	edited := cloneGraph(run.Graph)
	edited.Nodes[0].Params["prompt"] = "drifted"
	if err := store.EditWorkflowRunGraph(ctx, run.ID, run.Revision, edited); err != nil {
		t.Fatalf("EditWorkflowRunGraph: %v", err)
	}

	_, err = svc.ResolveWorkflowPublish(ctx, task.RootID, task.ID, act.ID, "approve", "")
	if !errors.Is(err, ErrWorkflowPublishStale) {
		t.Fatalf("approve after drift err = %v, want ErrWorkflowPublishStale", err)
	}
	if n := workflowCatalogCount(t, workflows); n != 0 {
		t.Fatalf("stale approval created %d workflows, want 0", n)
	}
	acts := NewActivityStore(store.db)
	stored, err := acts.Get(ctx, act.ID)
	if err != nil {
		t.Fatalf("GetActivity: %v", err)
	}
	if stored.Status != ActivityStatusFailed {
		t.Fatalf("card status = %q, want failed", stored.Status)
	}
}

func TestRouterSurfaceHasNoApproveOperation(t *testing.T) {
	env := &routerToolEnv{}
	for _, spec := range env.tools() {
		for _, banned := range []string{"approve", "resolve", "decide", "reject"} {
			if strings.Contains(spec.Name, banned) && spec.Name != "router_create_approval" {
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
	run, err := store.WorkflowRunForTask(ctx, task.ID)
	must(t, err, "run")
	inner := cloneGraph(run.Graph)
	inner.RootID = "source-root"
	inner.Nodes[0].Params["session_key"] = "source-session"
	inner.Nodes[0].Params["worktree_path"] = "source-worktree"
	run.Graph.Nodes = []WorkflowNode{{ID: "loop", Kind: NodeKindLoop, Params: map[string]any{"graph": inner, "session_key": "outer-session"}}}
	must(t, store.SaveWorkflowRun(ctx, run), "save")
	activity := publishActivityService(t, svc, task.RootID)
	act, err := activity.RequestWorkflowSave(ctx, task, "nested-save", "nested", run.Revision)
	must(t, err, "request")
	req := decodeSaveCard(t, act).Request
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
