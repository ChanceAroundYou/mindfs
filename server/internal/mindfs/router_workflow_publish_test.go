package mindfs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// save_workflow 的决议与校验契约。2026-12-21 起审批锚点是统一 pending_asks
// （ActionKind workflow.publish），不再写 Activity 影子行；「落待办 → 批准才写
// 目录」的门由 router_save_workflow_approval_test.go 钉住，这里管决议路径
// （批准、驳回、stale CAS、越权）与工具层校验。

// 批准走统一审批待办：快照里的图原样进目录（缺 agent 的节点由发布层补默认），
// 执行结果落在 ask 上；重复批准被 CAS 拒绝。
func TestAnswerWorkflowPublishApprovalApprovesSnapshot(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)
	decision := &RouterDecision{ID: "dec-publish-1", TaskID: task.ID, RootID: task.RootID}
	req, err := WorkflowPublishRequest{
		WorkflowID: "wf-review", Name: "代码复查", Scope: WorkflowScopeProject,
		Graph: WorkflowDefinition{Nodes: []WorkflowNode{{
			ID: "n1", Name: "干活的", Kind: NodeKindAgent,
			Params: map[string]any{"prompt": "干点活"},
		}}},
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if err := activity.recordWorkflowPublishRequest(ctx, decision, task, req); err != nil {
		t.Fatalf("recordWorkflowPublishRequest: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 ask, got %d", len(asks))
	}
	if asks[0].Status != PendingAskStatusPending || asks[0].ActionKind != PendingAskActionWorkflowPublish {
		t.Fatalf("ask = %+v, want pending workflow.publish approval", asks[0])
	}
	// 批准前目录一动不动。
	if versions := versionsOf(t, workflows, "wf-review"); len(versions) != 0 {
		t.Fatalf("catalog touched before approval: %d versions", len(versions))
	}
	// Activity 影子行不再写入。
	acts, err := NewActivityStore(store.db).List(ctx, task.ID)
	if err != nil {
		t.Fatalf("List activities: %v", err)
	}
	for _, act := range acts {
		if act.Type == ActivityTypeWorkflowPublish {
			t.Fatalf("legacy publish activity written: %s", act.ID)
		}
	}

	done, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, true, "", publishTestUser)
	if err != nil {
		t.Fatalf("AnswerWorkflowPublishApproval(approve): %v", err)
	}
	if done.Status != PendingAskStatusExecuted {
		t.Fatalf("ask status = %s, want executed", done.Status)
	}
	if got := done.ExecutionResult["workflow_id"]; got != "wf-review" {
		t.Fatalf("execution result workflow_id = %v, want wf-review", got)
	}
	versions := versionsOf(t, workflows, "wf-review")
	if len(versions) != 1 {
		t.Fatalf("want 1 published version, got %d", len(versions))
	}
	for _, n := range versions[0].Graph.Nodes {
		if got, _ := n.Params["agent"].(string); strings.TrimSpace(got) == "" {
			t.Fatalf("published node %q without agent: %+v", n.ID, n.Params)
		}
	}
	// 重复批准被 CAS 拒绝，不会第二次发布。
	if _, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, true, "", publishTestUser); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("second approval err = %v, want ErrPendingAskNotOpen", err)
	}
	if versions := versionsOf(t, workflows, "wf-review"); len(versions) != 1 {
		t.Fatalf("re-approval published again: %d versions", len(versions))
	}
}

// 批准全局 scope：publishedBy 记到人身上，scope 全局。
func TestAnswerWorkflowPublishApprovalApprovePublishesGlobal(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)
	decision := &RouterDecision{ID: "dec-publish-2", TaskID: task.ID, RootID: task.RootID}
	req, err := WorkflowPublishRequest{
		WorkflowID: "wf-review", Name: "代码复查", Scope: WorkflowScopeGlobal,
		Graph:  publishGraph(),
		Reason: "全任务可复用",
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if err := activity.recordWorkflowPublishRequest(ctx, decision, task, req); err != nil {
		t.Fatalf("recordWorkflowPublishRequest: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 ask, got %d", len(asks))
	}
	done, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, true, "", publishTestUser)
	if err != nil {
		t.Fatalf("AnswerWorkflowPublishApproval(approve): %v", err)
	}
	if done.Status != PendingAskStatusExecuted {
		t.Fatalf("ask status = %s, want executed", done.Status)
	}
	version, err := workflows.GetVersion(ctx, "wf-review:v1")
	if err != nil {
		t.Fatalf("GetVersion: %v", err)
	}
	if version.PublishedBy != "user" {
		t.Fatalf("publishedBy = %q, want user", version.PublishedBy)
	}
	// 全局作用域：root 归一为空（目录层没有 scope 字段，作用域落在 root 归一上）。
	if version.Graph.RootID != "" {
		t.Fatalf("global version root = %q, want normalized empty root", version.Graph.RootID)
	}
}

// 驳回：待办转 rejected，目录一个字节都不写；附言随决定留痕。
func TestAnswerWorkflowPublishApprovalRejectWritesNothing(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)
	decision := &RouterDecision{ID: "dec-publish-5", TaskID: task.ID, RootID: task.RootID}
	req, err := WorkflowPublishRequest{
		WorkflowID: "wf-review", Name: "代码复查", Scope: WorkflowScopeGlobal,
		Graph: publishGraph(), Reason: "驳回路径",
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if err := activity.recordWorkflowPublishRequest(ctx, decision, task, req); err != nil {
		t.Fatalf("recordWorkflowPublishRequest: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 ask, got %d", len(asks))
	}
	decided, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, false, "先不要固化", publishTestUser)
	if err != nil {
		t.Fatalf("AnswerWorkflowPublishApproval(reject): %v", err)
	}
	if decided.Status != PendingAskStatusRejected {
		t.Fatalf("ask status = %s, want rejected", decided.Status)
	}
	if decided.DecisionNote != "先不要固化" {
		t.Fatalf("decision note = %q, want 先不要固化", decided.DecisionNote)
	}
	if versions := versionsOf(t, workflows, "wf-review"); len(versions) != 0 {
		t.Fatalf("catalog touched by rejection: %d versions", len(versions))
	}
}

// 快照过期（草稿被改过）：执行按失败留痕，返回 stale，目录不动。
func TestAnswerWorkflowPublishApprovalStaleDraftFails(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)
	decision := &RouterDecision{ID: "dec-publish-6", TaskID: task.ID, RootID: task.RootID}
	req, err := WorkflowPublishRequest{
		WorkflowID: "wf-review", Name: "代码复查", Scope: WorkflowScopeProject,
		Graph:             publishGraph(),
		BaseDraftRevision: "v2",
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if err := activity.recordWorkflowPublishRequest(ctx, decision, task, req); err != nil {
		t.Fatalf("recordWorkflowPublishRequest: %v", err)
	}
	// 请求之后目录里出现了带草稿的条目：绑定过期，批准失效。
	if _, err := workflows.CreateDraft(ctx, "wf-review", "", "router", publishGraph()); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 ask, got %d", len(asks))
	}
	failed, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, true, "", publishTestUser)
	if !errors.Is(err, ErrWorkflowPublishStale) {
		t.Fatalf("approve stale err = %v, want ErrWorkflowPublishStale", err)
	}
	if failed.Status != PendingAskStatusFailed {
		t.Fatalf("ask status = %s, want failed", failed.Status)
	}
	if failed.ExecutionError == "" {
		t.Fatal("execution error empty, want stale reason")
	}
	if versions := versionsOf(t, workflows, "wf-review"); len(versions) != 0 {
		t.Fatalf("stale approval published: %d versions", len(versions))
	}
}

// 越权决议：非归属用户不能批准/驳回这张待办，目录不动。
func TestAnswerWorkflowPublishApprovalRejectsOtherUser(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)
	decision := &RouterDecision{ID: "dec-publish-7", TaskID: task.ID, RootID: task.RootID}
	req, err := WorkflowPublishRequest{
		WorkflowID: "wf-review", Name: "代码复查", Scope: WorkflowScopeProject,
		Graph: publishGraph(),
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if err := activity.recordWorkflowPublishRequest(ctx, decision, task, req); err != nil {
		t.Fatalf("recordWorkflowPublishRequest: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 ask, got %d", len(asks))
	}
	if _, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, true, "", "other-user"); !errors.Is(err, ErrPendingAskUnauthorized) {
		t.Fatalf("other-user approve err = %v, want ErrPendingAskUnauthorized", err)
	}
	if versions := versionsOf(t, workflows, "wf-review"); len(versions) != 0 {
		t.Fatalf("catalog touched by unauthorized decision: %d versions", len(versions))
	}
}

// 载荷往返：ask 的 ActionPayload 能还原卡片快照（执行靠它，不靠 Activity 行）。
func TestWorkflowPublishAskPayloadRoundTrips(t *testing.T) {
	store, svc, task, _ := newPublishFixture(t)
	ctx := context.Background()
	activity := publishActivityService(t, svc, task.RootID)
	decision := &RouterDecision{ID: "dec-publish-8", TaskID: task.ID, RootID: task.RootID}
	req, err := WorkflowPublishRequest{
		WorkflowID: "wf-review", Name: "代码复查", Scope: WorkflowScopeProject,
		Graph: publishGraph(), Reason: "载荷往返",
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if err := activity.recordWorkflowPublishRequest(ctx, decision, task, req); err != nil {
		t.Fatalf("recordWorkflowPublishRequest: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 ask, got %d", len(asks))
	}
	card, err := workflowPublishCardFromPayload(asks[0].ActionPayload)
	if err != nil {
		t.Fatalf("card from payload: %v", err)
	}
	if card.DecisionID != decision.ID || card.Request.WorkflowID != "wf-review" || card.Request.Scope != WorkflowScopeProject {
		t.Fatalf("card = %+v, want decision %s", card, decision.ID)
	}
	if len(card.Request.Graph.Nodes) != len(publishGraph().Nodes) {
		t.Fatalf("card graph nodes = %d, want %d", len(card.Request.Graph.Nodes), len(publishGraph().Nodes))
	}
	pre := asks[0].ActionPrecondition
	if pre["workflow_id"] != "wf-review" || pre["scope"] != string(WorkflowScopeProject) {
		t.Fatalf("precondition = %+v, want workflow_id/scope", pre)
	}
}

// 目录层 stale：请求钉住的 draft revision 过期时拒绝发布（不依赖审批路径）。
func TestCommitWorkflowPublishStaleWhenEntryAppearedAfterRequest(t *testing.T) {
	workflows := NewWorkflowStoreAt(t.TempDir())
	ctx := context.Background()
	req, err := WorkflowPublishRequest{
		WorkflowID: "wf-late", Name: "迟到条目", Scope: WorkflowScopeProject,
		Graph:             publishGraph(),
		BaseDraftRevision: "v9",
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if _, err := commitWorkflowPublish(ctx, workflows, req, "root-1", "router"); !errors.Is(err, ErrWorkflowPublishStale) {
		t.Fatalf("commit err = %v, want ErrWorkflowPublishStale", err)
	}
}

func TestSaveWorkflowToolRejectsAmbiguousSources(t *testing.T) {
	store, svc, task, _ := newPublishFixture(t)
	_ = svc
	env := nodeAdminToolEnv(t, store, task.ID)
	tool := toolByName(t, env, "router_edit_workflow")
	ctx := context.Background()

	cases := []struct {
		name string
		args string
		want string
	}{
		{"neither graph nor base", `{"workflow_id":"wf-x","scope":"project"}`, "graph or base_workflow_id"},
		{"both graph and base", `{"workflow_id":"wf-x","scope":"project","base_workflow_id":"wf-y","graph":{"nodes":[{"id":"a","kind":"agent"}]}}`, "not both"},
		{"bad scope", `{"workflow_id":"wf-x","scope":"everyone","graph":{"nodes":[{"id":"a","kind":"agent"}]}}`, "scope"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tool.Handler(ctx, json.RawMessage(tc.args))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

// 校验层：图的形状问题在动作校验里就要拒，不能等到写目录时才炸。
func TestValidateRouterActionsSaveWorkflowGraph(t *testing.T) {
	dangling := publishGraph()
	dangling.Edges = []WorkflowEdge{{From: "locate", To: "missing"}}
	action := RouterAction{
		Seq: 0, Kind: RouterActionSaveWorkflow,
		WorkflowID: "wf-x", Scope: WorkflowScopeProject, Graph: &dangling,
	}
	if err := validateRouterActions(nil, []RouterAction{action}, RouterConfig{}.Normalized()); err == nil {
		t.Fatal("dangling edge in save_workflow graph must be rejected")
	}
}
