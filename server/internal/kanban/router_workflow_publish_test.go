package kanban

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// save_workflow 的决议与校验契约。2026-12-19 起所有固化保存（新条目 / 派生 /
// 原位编辑）都落待批准卡、批准绑定 revision；「落卡 → 批准才写目录」的门
// 由 router_save_workflow_approval_test.go 钉住，这里管决议路径（legacy 卡、
// 批准、驳回、stale CAS）与工具层校验。

// 升级前落下的待批准卡，图里没有 agent。批准时不补，旧卡批出来的版本仍然
// 一执行就 "agent required" —— 卡片可能已经在队列里躺了几天。
func TestResolveWorkflowPublishFillsAgentOnLegacyCard(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	req, err := WorkflowPublishRequest{
		WorkflowID: "wf-legacy-card",
		Name:       "旧卡",
		Scope:      WorkflowScopeGlobal,
		Graph:      publishGraph(),
		Reason:     "升级前落下的待批准卡",
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	activity := publishActivityService(t, svc, task.RootID)
	decision := &RouterDecision{ID: "dec-legacy-card", TaskID: task.ID, RootID: task.RootID}
	if err := activity.recordWorkflowPublishRequest(ctx, decision, task, req); err != nil {
		t.Fatalf("recordWorkflowPublishRequest: %v", err)
	}
	cards := publishCards(t, store, task.ID)
	if len(cards) != 1 {
		t.Fatalf("want 1 card, got %d", len(cards))
	}
	if _, err := svc.ResolveWorkflowPublish(ctx, task.RootID, task.ID, cards[0].ID, "approve", ""); err != nil {
		t.Fatalf("ResolveWorkflowPublish(approve): %v", err)
	}
	versions := versionsOf(t, workflows, "wf-legacy-card")
	if len(versions) != 1 {
		t.Fatalf("want 1 published version, got %d", len(versions))
	}
	for _, n := range versions[0].Graph.Nodes {
		if got, _ := n.Params["agent"].(string); strings.TrimSpace(got) == "" {
			t.Fatalf("legacy card published node %q without agent: %+v", n.ID, n.Params)
		}
	}
}

// 批准（legacy 卡路径）：真正写控制面，全局条目的 root 为空，卡片转 completed。
// 这里直接落一张待批准卡来走决议路径。
func TestResolveWorkflowPublishApprovePublishesGlobal(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	decision := &RouterDecision{ID: "dec-publish-4", TaskID: task.ID, RootID: task.RootID}
	req, err := WorkflowPublishRequest{
		WorkflowID: "wf-review", Name: "代码复查", Scope: WorkflowScopeGlobal,
		Graph: publishGraph(), Reason: "全局条目批准路径", SourceRunID: "run-publish",
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if err := publishActivityService(t, svc, task.RootID).recordWorkflowPublishRequest(ctx, decision, task, req); err != nil {
		t.Fatalf("recordWorkflowPublishRequest: %v", err)
	}
	cards := publishCards(t, store, task.ID)
	if len(cards) != 1 {
		t.Fatalf("want 1 card, got %d", len(cards))
	}

	act, err := svc.ResolveWorkflowPublish(ctx, task.RootID, task.ID, cards[0].ID, "approve", "")
	if err != nil {
		t.Fatalf("ResolveWorkflowPublish(approve): %v", err)
	}
	if act.Status != ActivityStatusCompleted {
		t.Fatalf("card status after approval = %q, want completed", act.Status)
	}
	versions := versionsOf(t, workflows, "wf-review")
	if len(versions) != 1 {
		t.Fatalf("want 1 published version after approval, got %d", len(versions))
	}
	if versions[0].Graph.RootID != "" {
		t.Fatalf("global version root = %q, want empty (global)", versions[0].Graph.RootID)
	}
	// 重复批准是幂等拒绝，不是再发布一次。
	if _, err := svc.ResolveWorkflowPublish(ctx, task.RootID, task.ID, cards[0].ID, "approve", ""); !errors.Is(err, ErrWorkflowPublishDecided) {
		t.Fatalf("second approval err = %v, want ErrWorkflowPublishDecided", err)
	}
	if versions := versionsOf(t, workflows, "wf-review"); len(versions) != 1 {
		t.Fatalf("re-approval published again: %d versions", len(versions))
	}
}

// 驳回（legacy 卡路径）：卡片转 cancelled，目录一个字节都不写。
func TestResolveWorkflowPublishRejectWritesNothing(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	decision := &RouterDecision{ID: "dec-publish-5", TaskID: task.ID, RootID: task.RootID}
	req, err := WorkflowPublishRequest{
		WorkflowID: "wf-review", Name: "代码复查", Scope: WorkflowScopeGlobal,
		Graph: publishGraph(), Reason: "驳回路径",
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if err := publishActivityService(t, svc, task.RootID).recordWorkflowPublishRequest(ctx, decision, task, req); err != nil {
		t.Fatalf("recordWorkflowPublishRequest: %v", err)
	}
	cards := publishCards(t, store, task.ID)
	act, err := svc.ResolveWorkflowPublish(ctx, task.RootID, task.ID, cards[0].ID, "reject", "先不要固化")
	if err != nil {
		t.Fatalf("ResolveWorkflowPublish(reject): %v", err)
	}
	if act.Status != ActivityStatusCancelled {
		t.Fatalf("card status after reject = %q, want cancelled", act.Status)
	}
	if !strings.Contains(act.Body, "先不要固化") {
		t.Fatalf("reject note lost: %q", act.Body)
	}
	if exists, err := workflows.WorkflowExists(ctx, "wf-review"); err != nil || exists {
		t.Fatalf("reject must not touch the catalog, exists=%v err=%v", exists, err)
	}
}

// 草稿在等待批准期间被改过：批准被拒（CAS），卡片转 failed，不覆盖别人的改动。
func TestResolveWorkflowPublishStaleDraftFails(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	graph := publishGraph()
	if _, err := commitWorkflowPublish(ctx, workflows, WorkflowPublishRequest{
		WorkflowID: "wf-review", Name: "代码复查", Scope: WorkflowScopeProject, Graph: graph,
	}, task.RootID, "user"); err != nil {
		t.Fatalf("seed publish: %v", err)
	}
	decision := &RouterDecision{ID: "dec-publish-6", TaskID: task.ID, RootID: task.RootID}
	seedDraft, err := workflows.GetDraft(ctx, "wf-review")
	if err != nil {
		t.Fatalf("GetDraft: %v", err)
	}
	req, err := WorkflowPublishRequest{
		WorkflowID: "wf-review", Name: "代码复查", Scope: WorkflowScopeProject,
		Graph: publishGraph(), Reason: "stale 路径", BaseDraftRevision: seedDraft.Revision,
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if err := publishActivityService(t, svc, task.RootID).recordWorkflowPublishRequest(ctx, decision, task, req); err != nil {
		t.Fatalf("recordWorkflowPublishRequest: %v", err)
	}
	// 等待期间有人（例如另一个会话）改了草稿。
	draft, err := workflows.GetDraft(ctx, "wf-review")
	if err != nil {
		t.Fatalf("GetDraft: %v", err)
	}
	edited := publishGraph()
	edited.Nodes = append(edited.Nodes, WorkflowNode{ID: "check", Name: "复核", Kind: NodeKindAgent, Params: map[string]any{"prompt": "复核"}})
	edited.Edges = append(edited.Edges, WorkflowEdge{From: "fix", To: "check"})
	if _, err := workflows.UpdateDraft(ctx, "wf-review", draft.Revision, "user", edited); err != nil {
		t.Fatalf("UpdateDraft: %v", err)
	}

	cards := publishCards(t, store, task.ID)
	act, err := svc.ResolveWorkflowPublish(ctx, task.RootID, task.ID, cards[0].ID, "approve", "")
	if !errors.Is(err, ErrWorkflowPublishStale) {
		t.Fatalf("stale approval err = %v, want ErrWorkflowPublishStale", err)
	}
	if act.Status != ActivityStatusFailed {
		t.Fatalf("stale card status = %q, want failed", act.Status)
	}
	if versions := versionsOf(t, workflows, "wf-review"); len(versions) != 1 {
		t.Fatalf("stale approval must not publish, got %d versions", len(versions))
	}
}

// 提出请求时目录里还没有这个 id，等待批准期间别人把它建了出来：批准看的
// 「新条目」已经不存在了，必须按 stale 失败，绝不静默覆盖别人刚建的草稿。
func TestCommitWorkflowPublishStaleWhenEntryAppearedAfterRequest(t *testing.T) {
	_, _, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	other := publishGraph()
	other.Nodes = append(other.Nodes, WorkflowNode{ID: "check", Name: "复核", Kind: NodeKindAgent, Params: map[string]any{"prompt": "复核"}})
	other.Edges = append(other.Edges, WorkflowEdge{From: "fix", To: "check"})
	if _, err := workflows.CreateDraft(ctx, "wf-review", task.RootID, "someone", other); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}

	_, err := commitWorkflowPublish(ctx, workflows, WorkflowPublishRequest{
		WorkflowID: "wf-review", Name: "代码复查", Scope: WorkflowScopeProject, Graph: publishGraph(),
	}, task.RootID, "user")
	if !errors.Is(err, ErrWorkflowPublishStale) {
		t.Fatalf("commit err = %v, want ErrWorkflowPublishStale", err)
	}
	draft, err := workflows.GetDraft(ctx, "wf-review")
	if err != nil {
		t.Fatalf("GetDraft: %v", err)
	}
	if len(draft.Graph.Nodes) != len(other.Nodes) {
		t.Fatalf("别人的草稿被覆盖了：%+v", draft.Graph.Nodes)
	}
	if versions := versionsOf(t, workflows, "wf-review"); len(versions) != 0 {
		t.Fatalf("stale 提交不得发布版本，got %d", len(versions))
	}
}

// 工具层：graph 与 base_workflow_id 互斥，两个都不给也是错。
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
