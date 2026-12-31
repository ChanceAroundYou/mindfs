package mindfs

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// save_workflow 的审批门（2026-12-21 起锚点是统一 pending_asks：批准前目录
// 一动不动；批准绑定请求时看到的 revision 做 CAS；过期 revision 拒绝；驳回
// 什么都不写；批准只生效一次）。决议只认 AnswerWorkflowPublishApproval 的人工
// 决定 —— 工具面（含 runtime-event 回合产生的决策）没有任何客户端回传的批准
// 可以绕过这条门。

func applySaveWorkflow(t *testing.T, svc *Service, task Task, action RouterAction, decisionID string) error {
	t.Helper()
	decision := &RouterDecision{ID: decisionID, TaskID: task.ID, RootID: task.RootID}
	return publishActivityService(t, svc, task.RootID).applyRouteSaveWorkflow(context.Background(), decision, task, action)
}

func approveAsk(t *testing.T, svc *Service, task Task, ask PendingAsk) PendingAsk {
	t.Helper()
	approved, err := svc.AnswerWorkflowPublishApproval(context.Background(), task.RootID, task.ID, ask.ID, true, "", publishTestUser)
	if err != nil {
		t.Fatalf("AnswerWorkflowPublishApproval approve: %v", err)
	}
	return approved
}

// seedTemplate 走发布镜像（syncCanonicalWorkflow）造一条已知 id 的目录条目；
// SaveWorkflowTemplate 只接受已存在的 id，不能拿来凭空建条目。
func seedTemplate(t *testing.T, workflows *WorkflowStore, task Task, id, name, prompt string) Workflow {
	t.Helper()
	graph := WorkflowDefinition{Nodes: []WorkflowNode{{
		ID: "edit", Name: "编辑", Kind: NodeKindAgent,
		Params: map[string]any{"agent": "claude", "prompt": prompt},
	}}}
	if _, err := commitWorkflowPublish(context.Background(), workflows, WorkflowPublishRequest{
		WorkflowID: id, Name: name, Scope: WorkflowScopeProject, Graph: graph,
	}, task.RootID, "user"); err != nil {
		t.Fatalf("seed publish %s: %v", id, err)
	}
	wf, err := workflows.GetWorkflow(context.Background(), id)
	if err != nil {
		t.Fatalf("GetWorkflow %s: %v", id, err)
	}
	return wf
}

func editAction(workflowID string, graph WorkflowDefinition, baseRevision string) RouterAction {
	return RouterAction{
		Kind:         RouterActionSaveWorkflow,
		WorkflowID:   workflowID,
		Scope:        WorkflowScopeProject,
		Graph:        &graph,
		BaseRevision: baseRevision,
		Reason:       "步骤需要微调",
	}
}

// 项目级新条目也落待批准待办：批准前目录里什么都没有。
func TestSaveWorkflowProjectScopeWaitsForApproval(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	if err := applySaveWorkflow(t, svc, task, publishAction(WorkflowScopeProject), "dec-project"); err != nil {
		t.Fatalf("applyRouteSaveWorkflow: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 approval ask, got %d", len(asks))
	}
	if asks[0].Status != PendingAskStatusPending {
		t.Fatalf("ask status = %q, want pending", asks[0].Status)
	}
	if versions := versionsOf(t, workflows, "wf-review"); len(versions) != 0 {
		t.Fatalf("approval pending: catalog must stay untouched, got %d versions", len(versions))
	}
	if exists, err := workflows.WorkflowExists(ctx, "wf-review"); err != nil || exists {
		t.Fatalf("approval pending: workflow must not exist (exists=%v err=%v)", exists, err)
	}
}

// 批准后才发布：作用域归一、agent 补齐、来源 Run 都按请求时快照落库。
func TestSaveWorkflowApprovalPublishesOnApprove(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	if err := applySaveWorkflow(t, svc, task, publishAction(WorkflowScopeProject), "dec-approve"); err != nil {
		t.Fatalf("applyRouteSaveWorkflow: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 approval ask, got %d", len(asks))
	}
	approved := approveAsk(t, svc, task, asks[0])
	if approved.Status != PendingAskStatusExecuted {
		t.Fatalf("ask status after approve = %q, want executed", approved.Status)
	}
	versions := versionsOf(t, workflows, "wf-review")
	if len(versions) != 1 {
		t.Fatalf("want 1 published version after approve, got %d", len(versions))
	}
	if versions[0].Graph.RootID != task.RootID {
		t.Fatalf("project-scope version root = %q, want task root %q", versions[0].Graph.RootID, task.RootID)
	}
	if got := len(versions[0].Graph.Nodes); got != 2 {
		t.Fatalf("published graph nodes = %d, want 2", got)
	}
	meta, err := workflows.GetMeta(context.Background(), "wf-review")
	if err != nil {
		t.Fatalf("GetMeta: %v", err)
	}
	if meta.SourceRunID != "run-publish" {
		t.Fatalf("published source run = %q, want run-publish", meta.SourceRunID)
	}
	for _, n := range versions[0].Graph.Nodes {
		if got, _ := n.Params["agent"].(string); strings.TrimSpace(got) != defaultRouterAgent {
			t.Fatalf("published node %q agent = %q, want %q", n.ID, got, defaultRouterAgent)
		}
	}
}

// 全局条目同样要批准；批准后 root 归一为空。
func TestSaveWorkflowGlobalScopeWaitsForApproval(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	if err := applySaveWorkflow(t, svc, task, publishAction(WorkflowScopeGlobal), "dec-global"); err != nil {
		t.Fatalf("applyRouteSaveWorkflow: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 || asks[0].Status != PendingAskStatusPending {
		t.Fatalf("global save must drop one pending ask, got %d asks", len(asks))
	}
	if versions := versionsOf(t, workflows, "wf-review"); len(versions) != 0 {
		t.Fatalf("approval pending: catalog must stay untouched, got %d versions", len(versions))
	}
	approveAsk(t, svc, task, asks[0])
	versions := versionsOf(t, workflows, "wf-review")
	if len(versions) != 1 {
		t.Fatalf("want 1 published version after approve, got %d", len(versions))
	}
	if versions[0].Graph.RootID != "" {
		t.Fatalf("global version root = %q, want normalized empty root", versions[0].Graph.RootID)
	}
}

// 覆盖已有条目：批准前目录保持原样，批准后再发一版。
func TestSaveWorkflowExistingIDWaitsForApproval(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	if _, err := commitWorkflowPublish(context.Background(), workflows, WorkflowPublishRequest{
		WorkflowID: "wf-review", Name: "代码复查", Scope: WorkflowScopeProject, Graph: publishGraph(),
	}, task.RootID, "user"); err != nil {
		t.Fatalf("seed publish: %v", err)
	}
	if err := applySaveWorkflow(t, svc, task, publishAction(WorkflowScopeProject), "dec-existing"); err != nil {
		t.Fatalf("applyRouteSaveWorkflow: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 approval ask, got %d", len(asks))
	}
	if versions := versionsOf(t, workflows, "wf-review"); len(versions) != 1 {
		t.Fatalf("approval pending: catalog must keep only the seeded version, got %d", len(versions))
	}
	approveAsk(t, svc, task, asks[0])
	if versions := versionsOf(t, workflows, "wf-review"); len(versions) != 2 {
		t.Fatalf("approved publish must add a version, got %d", len(versions))
	}
}

// 派生：批准前不写；批准后新条目带来源图，不继承版本链。
func TestSaveWorkflowDeriveWaitsForApproval(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	if _, err := commitWorkflowPublish(ctx, workflows, WorkflowPublishRequest{
		WorkflowID: "wf-base", Name: "基线", Scope: WorkflowScopeProject,
		Graph: WorkflowDefinition{Nodes: []WorkflowNode{{
			ID: "base", Name: "基线", Kind: NodeKindAgent,
			Params: map[string]any{"agent": "codex", "prompt": "do the base thing"},
		}}},
	}, task.RootID, "user"); err != nil {
		t.Fatalf("seed base: %v", err)
	}
	action := RouterAction{Seq: 0, Kind: RouterActionSaveWorkflow, WorkflowID: "wf-derived", Scope: WorkflowScopeProject, DerivedFrom: "wf-base"}
	if err := applySaveWorkflow(t, svc, task, action, "dec-derive"); err != nil {
		t.Fatalf("applyRouteSaveWorkflow: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 || asks[0].Status != PendingAskStatusPending {
		t.Fatalf("derive must drop one pending ask, got %d asks", len(asks))
	}
	if versions := versionsOf(t, workflows, "wf-derived"); len(versions) != 0 {
		t.Fatalf("approval pending: derived workflow must not exist, got %d versions", len(versions))
	}
	approveAsk(t, svc, task, asks[0])
	derived := versionsOf(t, workflows, "wf-derived")
	if len(derived) != 1 {
		t.Fatalf("want 1 derived version after approve, got %d", len(derived))
	}
	if len(derived[0].Graph.Nodes) != 1 {
		t.Fatalf("derived graph nodes = %d, want 1 copied from base", len(derived[0].Graph.Nodes))
	}
	if derived[0].Graph.RootID != task.RootID {
		t.Fatalf("derived project-scope root = %q, want %q", derived[0].Graph.RootID, task.RootID)
	}
	if got, _ := derived[0].Graph.Nodes[0].Params["prompt"].(string); got != "do the base thing" {
		t.Fatalf("derived prompt = %q, want copied base graph prompt", got)
	}
	if got, _ := derived[0].Graph.Nodes[0].Params["agent"].(string); got != "codex" {
		t.Fatalf("derived agent = %q, want codex copied from base", got)
	}
	meta, err := workflows.GetMeta(ctx, "wf-derived")
	if err != nil {
		t.Fatalf("GetMeta: %v", err)
	}
	if len(meta.Tags) == 0 || meta.Tags[0] != "derived:wf-base" {
		t.Fatalf("derived tag = %v, want [derived:wf-base]", meta.Tags)
	}
}

// 原位编辑：绑定 inspect 到的 revision 落待办；批准前目录一动不动。
func TestInPlaceEditWaitsForApprovalBoundToRevision(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	seed := seedTemplate(t, workflows, task, "wf-inplace", "旧名", "old prompt")
	edited := WorkflowDefinition{Nodes: []WorkflowNode{{
		ID: "edit", Name: "编辑", Kind: NodeKindAgent,
		Params: map[string]any{"agent": "claude", "prompt": "new prompt"},
	}}}
	if err := applySaveWorkflow(t, svc, task, editAction("wf-inplace", edited, seed.Revision), "dec-edit"); err != nil {
		t.Fatalf("applyRouteSaveWorkflow: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 || asks[0].Status != PendingAskStatusPending {
		t.Fatalf("edit must drop one pending ask, got %d asks", len(asks))
	}
	card, err := workflowPublishCardFromPayload(asks[0].ActionPayload)
	if err != nil {
		t.Fatalf("ask payload: %v", err)
	}
	if card.Request.TemplateBaseRevision != seed.Revision {
		t.Fatalf("ask binds %q, want %q", card.Request.TemplateBaseRevision, seed.Revision)
	}
	after, err := workflows.GetWorkflow(ctx, "wf-inplace")
	if err != nil {
		t.Fatalf("GetWorkflow: %v", err)
	}
	if after.Revision != seed.Revision {
		t.Fatalf("approval pending: catalog revision = %q, want untouched %q", after.Revision, seed.Revision)
	}
	if got, _ := after.Graph.Nodes[0].Params["prompt"].(string); got != "old prompt" {
		t.Fatalf("approval pending: catalog prompt = %q, want untouched old prompt", got)
	}
}

// 批准只生效一次：revision 前进一档，重复批准被拒且不重复写。
func TestInPlaceEditApprovalAppliesOnce(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	seed := seedTemplate(t, workflows, task, "wf-inplace", "旧名", "old prompt")
	edited := WorkflowDefinition{Nodes: []WorkflowNode{{
		ID: "edit", Name: "编辑", Kind: NodeKindAgent,
		Params: map[string]any{"agent": "claude", "prompt": "new prompt"},
	}}}
	if err := applySaveWorkflow(t, svc, task, editAction("wf-inplace", edited, seed.Revision), "dec-edit-once"); err != nil {
		t.Fatalf("applyRouteSaveWorkflow: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 approval ask, got %d", len(asks))
	}
	approveAsk(t, svc, task, asks[0])
	wf, err := workflows.GetWorkflow(ctx, "wf-inplace")
	if err != nil {
		t.Fatalf("GetWorkflow: %v", err)
	}
	if wf.Revision == seed.Revision {
		t.Fatalf("approve did not advance revision, still %q", wf.Revision)
	}
	if got, _ := wf.Graph.Nodes[0].Params["prompt"].(string); got != "new prompt" {
		t.Fatalf("approved graph prompt = %q, want new prompt", got)
	}
	// 重复批准：待办已执行，拒绝且不重复写。
	if _, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, true, "", publishTestUser); !errors.Is(err, ErrPendingAskNotOpen) {
		t.Fatalf("repeat approve err = %v, want ErrPendingAskNotOpen", err)
	}
	again, err := workflows.GetWorkflow(ctx, "wf-inplace")
	if err != nil {
		t.Fatalf("GetWorkflow: %v", err)
	}
	if again.Revision != wf.Revision {
		t.Fatalf("repeat approve changed revision %q -> %q, want single write", wf.Revision, again.Revision)
	}
}

// 条目在批准前被改过：批准失效，目录保持别人的版本，待办落失败。
func TestInPlaceEditApprovalStaleRevisionFails(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	seed := seedTemplate(t, workflows, task, "wf-inplace", "旧名", "old prompt")
	edited := WorkflowDefinition{Nodes: []WorkflowNode{{
		ID: "edit", Name: "编辑", Kind: NodeKindAgent,
		Params: map[string]any{"agent": "claude", "prompt": "new prompt"},
	}}}
	if err := applySaveWorkflow(t, svc, task, editAction("wf-inplace", edited, seed.Revision), "dec-edit-stale"); err != nil {
		t.Fatalf("applyRouteSaveWorkflow: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 approval ask, got %d", len(asks))
	}
	// 别人先改到下一版。
	theirs := WorkflowDefinition{Nodes: []WorkflowNode{{
		ID: "edit", Name: "编辑", Kind: NodeKindAgent,
		Params: map[string]any{"agent": "claude", "prompt": "theirs"},
	}}}
	if _, err := workflows.SaveWorkflowTemplate(ctx, "wf-inplace", seed.Revision, "旧名", "user", theirs, nil, nil); err != nil {
		t.Fatalf("concurrent edit: %v", err)
	}
	failed, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, true, "", publishTestUser)
	if !errors.Is(err, ErrWorkflowPublishStale) {
		t.Fatalf("approve err = %v, want ErrWorkflowPublishStale", err)
	}
	wf, err := workflows.GetWorkflow(ctx, "wf-inplace")
	if err != nil {
		t.Fatalf("GetWorkflow: %v", err)
	}
	if got, _ := wf.Graph.Nodes[0].Params["prompt"].(string); got != "theirs" {
		t.Fatalf("stale approve overwrote catalog: prompt = %q, want theirs", got)
	}
	if failed.Status != PendingAskStatusFailed {
		t.Fatalf("ask status after stale approve = %v, want failed", failed.Status)
	}
}

// base_revision 在落待办时已经过期：直接拒绝，不落待办也不写。
func TestInPlaceEditRejectsStaleBaseRevision(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	seed := seedTemplate(t, workflows, task, "wf-inplace", "旧名", "old prompt")
	theirs := WorkflowDefinition{Nodes: []WorkflowNode{{
		ID: "edit", Name: "编辑", Kind: NodeKindAgent,
		Params: map[string]any{"agent": "claude", "prompt": "theirs"},
	}}}
	if _, err := workflows.SaveWorkflowTemplate(ctx, "wf-inplace", seed.Revision, "旧名", "user", theirs, nil, nil); err != nil {
		t.Fatalf("concurrent edit: %v", err)
	}
	edited := WorkflowDefinition{Nodes: []WorkflowNode{{
		ID: "edit", Name: "编辑", Kind: NodeKindAgent,
		Params: map[string]any{"agent": "claude", "prompt": "new prompt"},
	}}}
	err := applySaveWorkflow(t, svc, task, editAction("wf-inplace", edited, seed.Revision), "dec-stale-apply")
	if err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("apply err = %v, want stale rejection", err)
	}
	if asks := publishAsks(t, store, task.ID); len(asks) != 0 {
		t.Fatalf("stale base_revision must not drop an ask, got %d asks", len(asks))
	}
	wf, err := workflows.GetWorkflow(ctx, "wf-inplace")
	if err != nil {
		t.Fatalf("GetWorkflow: %v", err)
	}
	if got, _ := wf.Graph.Nodes[0].Params["prompt"].(string); got != "theirs" {
		t.Fatalf("rejected apply touched catalog: prompt = %q, want theirs", got)
	}
}

// 驳回：待办落 rejected，目录一动不动（原位编辑）。
func TestInPlaceEditApprovalRejectWritesNothing(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	seed := seedTemplate(t, workflows, task, "wf-inplace", "旧名", "old prompt")
	edited := WorkflowDefinition{Nodes: []WorkflowNode{{
		ID: "edit", Name: "编辑", Kind: NodeKindAgent,
		Params: map[string]any{"agent": "claude", "prompt": "new prompt"},
	}}}
	if err := applySaveWorkflow(t, svc, task, editAction("wf-inplace", edited, seed.Revision), "dec-edit-reject"); err != nil {
		t.Fatalf("applyRouteSaveWorkflow: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 approval ask, got %d", len(asks))
	}
	decided, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, false, "", publishTestUser)
	if err != nil {
		t.Fatalf("AnswerWorkflowPublishApproval reject: %v", err)
	}
	wf, err := workflows.GetWorkflow(ctx, "wf-inplace")
	if err != nil {
		t.Fatalf("GetWorkflow: %v", err)
	}
	if wf.Revision != seed.Revision {
		t.Fatalf("reject changed revision %q -> %q, want nothing written", seed.Revision, wf.Revision)
	}
	if decided.Status != PendingAskStatusRejected {
		t.Fatalf("ask status after reject = %v, want rejected", decided.Status)
	}
}

// 驳回：新条目待办也不写目录（发布路径的拒绝面）。
func TestSaveWorkflowApprovalRejectWritesNothing(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	if err := applySaveWorkflow(t, svc, task, publishAction(WorkflowScopeProject), "dec-reject"); err != nil {
		t.Fatalf("applyRouteSaveWorkflow: %v", err)
	}
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 approval ask, got %d", len(asks))
	}
	if _, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, false, "", publishTestUser); err != nil {
		t.Fatalf("AnswerWorkflowPublishApproval reject: %v", err)
	}
	if versions := versionsOf(t, workflows, "wf-review"); len(versions) != 0 {
		t.Fatalf("reject must not write catalog, got %d versions", len(versions))
	}
	if exists, err := workflows.WorkflowExists(ctx, "wf-review"); err != nil || exists {
		t.Fatalf("reject must not create workflow (exists=%v err=%v)", exists, err)
	}
}
