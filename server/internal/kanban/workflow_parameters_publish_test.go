package kanban

import (
	"context"
	"strings"
	"testing"
)

func TestUpdateDraftDropsParametersUnreferencedByNewGraph(t *testing.T) {
	dir := t.TempDir()
	s := newWorkflowStore(dir)
	ctx := context.Background()
	graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "run in {param.project_path} on {param.branch}",
	}))
	if _, err := s.CreateDraft(ctx, "wf-drop", "", "agent", graph); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	s.mu.Lock()
	f, _ := s.loadLocked()
	f.Drafts["wf-drop"].Parameters = []WorkflowParameter{
		{Name: "project_path", Kind: WorkflowParameterKindPath, Value: "/old"},
		{Name: "branch", Kind: WorkflowParameterKindBranch, Value: "main"},
	}
	_ = s.saveLocked(f)
	s.mu.Unlock()
	seeded, err := s.GetDraft(ctx, "wf-drop")
	if err != nil {
		t.Fatal(err)
	}

	newGraph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "run in {param.project_path}",
	}))
	updated, err := s.UpdateDraft(ctx, "wf-drop", seeded.Revision, "agent", newGraph)
	if err != nil {
		t.Fatalf("UpdateDraft: %v", err)
	}
	if got := paramByName(updated.Parameters, "branch"); got != nil {
		t.Fatalf("unreferenced branch parameter should be dropped, got %+v", updated.Parameters)
	}
	if got := paramByName(updated.Parameters, "project_path"); got == nil || got.Value != "/old" {
		t.Fatalf("referenced project_path should remain, got %+v", updated.Parameters)
	}

	v, err := s.PublishDraft(ctx, "wf-drop", updated.Revision, "user")
	if err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	if got := paramByName(v.Parameters, "branch"); got != nil {
		t.Fatalf("published version should not contain stale branch parameter: %+v", v.Parameters)
	}
}

func TestApplyWorkflowDraftPatchDropsParametersUnreferencedByNewGraph(t *testing.T) {
	dir := t.TempDir()
	s := newWorkflowStore(dir)
	ctx := context.Background()
	graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "run in {param.project_path} on {param.branch}",
	}))
	if _, err := s.CreateDraft(ctx, "wf-patch-drop", "", "agent", graph); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	s.mu.Lock()
	f, _ := s.loadLocked()
	f.Drafts["wf-patch-drop"].Parameters = []WorkflowParameter{
		{Name: "project_path", Kind: WorkflowParameterKindPath, Value: "/old"},
		{Name: "branch", Kind: WorkflowParameterKindBranch, Value: "main"},
	}
	_ = s.saveLocked(f)
	s.mu.Unlock()
	d, err := s.GetDraft(ctx, "wf-patch-drop")
	if err != nil {
		t.Fatal(err)
	}

	updated, _, err := s.ApplyWorkflowDraftPatch(ctx, "wf-patch-drop", WorkflowPatch{
		BaseRevision: d.Revision,
		Operations: []WorkflowPatchOperation{{
			ID:     "op-1",
			Op:     "update_future_node",
			NodeID: "n1",
			Node:   &WorkflowNode{ID: "n1", Kind: NodeKindAgent, Name: "n1", Params: map[string]any{"prompt": "run in {param.project_path}"}},
		}},
	})
	if err != nil {
		t.Fatalf("ApplyWorkflowDraftPatch: %v", err)
	}
	if got := paramByName(updated.Parameters, "branch"); got != nil {
		t.Fatalf("unreferenced branch parameter should be dropped, got %+v", updated.Parameters)
	}
	if got := paramByName(updated.Parameters, "project_path"); got == nil || got.Value != "/old" {
		t.Fatalf("referenced project_path should remain, got %+v", updated.Parameters)
	}

	v, err := s.PublishDraft(ctx, "wf-patch-drop", updated.Revision, "user")
	if err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	if got := paramByName(v.Parameters, "branch"); got != nil {
		t.Fatalf("published version should not contain stale branch parameter: %+v", v.Parameters)
	}
}

func TestPublishDraftFiltersStaleParametersFromVersion(t *testing.T) {
	dir := t.TempDir()
	s := newWorkflowStore(dir)
	ctx := context.Background()
	graph := wfDef(wfNodeWithParams("n1", NodeKindAgent, map[string]any{
		"prompt": "run in {param.project_path}",
	}))
	if _, err := s.CreateDraft(ctx, "wf-stale-pub", "", "agent", graph); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	d, err := s.GetDraft(ctx, "wf-stale-pub")
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	f, _ := s.loadLocked()
	f.Drafts["wf-stale-pub"].Parameters = []WorkflowParameter{
		{Name: "project_path", Kind: WorkflowParameterKindPath, Value: "/old"},
		{Name: "branch", Kind: WorkflowParameterKindBranch, Value: "main"},
	}
	_ = s.saveLocked(f)
	s.mu.Unlock()

	// 预置 meta 行：没有这一行时 publishDraftLocked 的 meta.Parameters 同步分支
	// 根本不会执行，断言会退化成「nil 里没有 branch」的空转。
	if err := s.UpdateMeta(ctx, "wf-stale-pub", &WorkflowMeta{
		Name: "Stale publish",
		Parameters: []WorkflowParameter{
			{Name: "branch", Kind: WorkflowParameterKindBranch, Value: "main"},
		},
	}); err != nil {
		t.Fatalf("UpdateMeta seed: %v", err)
	}

	v, err := s.PublishDraft(ctx, "wf-stale-pub", d.Revision, "user")
	if err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	if got := paramByName(v.Parameters, "branch"); got != nil {
		t.Fatalf("published version should not contain stale branch parameter: %+v", v.Parameters)
	}
	if got := paramByName(v.Parameters, "project_path"); got == nil || got.Value != "/old" {
		t.Fatalf("referenced project_path should remain, got %+v", v.Parameters)
	}
	meta, err := s.GetMeta(ctx, "wf-stale-pub")
	if err != nil {
		t.Fatalf("GetMeta: %v", err)
	}
	if meta.Name != "Stale publish" {
		t.Fatalf("meta row was not reused by publish, name = %q", meta.Name)
	}
	if got := paramByName(meta.Parameters, "branch"); got != nil {
		t.Fatalf("meta should not retain stale branch parameter: %+v", meta.Parameters)
	}
	if got := paramByName(meta.Parameters, "project_path"); got == nil || got.Value != "/old" {
		t.Fatalf("meta should carry the filtered published parameters, got %+v", meta.Parameters)
	}
}

// derived_from 的参数化 Workflow 必须带上来源版本的参数默认值；否则发布出的新
// 版本会把 {param.*} 冻结成没有值的占位符，运行时直接漏给 Agent。
func TestDerivedWorkflowPublishPreservesBaseParameters(t *testing.T) {
	store, svc, task, workflows := newPublishFixture(t)
	ctx := context.Background()
	base := publishGraph()
	base.RootID = ""
	base.Nodes[0].Params["prompt"] = "run in {param.project_path}"
	if _, err := commitWorkflowPublish(ctx, workflows, WorkflowPublishRequest{
		WorkflowID: "wf-param-base",
		Name:       "参数基础",
		Scope:      WorkflowScopeProject,
		Graph:      base,
		Parameters: []WorkflowParameter{{Name: "project_path", Kind: WorkflowParameterKindPath, Value: "/srv/app"}},
	}, task.RootID, "user"); err != nil {
		t.Fatalf("seed base version: %v", err)
	}

	action := RouterAction{
		Kind:         RouterActionSaveWorkflow,
		WorkflowID:   "wf-param-derived",
		WorkflowName: "参数派生",
		Scope:        WorkflowScopeProject,
		DerivedFrom:  "wf-param-base",
		Reason:       "派生时保留参数默认值",
	}
	decision := &RouterDecision{ID: "decision-derived-param", TaskID: task.ID, RootID: task.RootID}
	if err := publishActivityService(t, svc, task.RootID).applyRouteSaveWorkflow(ctx, decision, task, action); err != nil {
		t.Fatalf("applyRouteSaveWorkflow: %v", err)
	}
	// 2026-12-19 起固化保存都要用户批准，批准后才写目录（2026-12-21 起锚点是统一 pending_asks）。
	asks := publishAsks(t, store, task.ID)
	if len(asks) != 1 {
		t.Fatalf("want 1 approval ask, got %d", len(asks))
	}
	if _, err := svc.AnswerWorkflowPublishApproval(ctx, task.RootID, task.ID, asks[0].ID, true, "", publishTestUser); err != nil {
		t.Fatalf("AnswerWorkflowPublishApproval approve: %v", err)
	}
	versions := versionsOf(t, workflows, "wf-param-derived")
	if len(versions) != 1 {
		t.Fatalf("want 1 derived version, got %d", len(versions))
	}
	got := paramByName(versions[0].Parameters, "project_path")
	if got == nil || got.Value != "/srv/app" {
		t.Fatalf("derived parameters = %+v, want project_path=/srv/app", versions[0].Parameters)
	}
	prompt, _ := versions[0].Graph.Nodes[0].Params["prompt"].(string)
	if !strings.Contains(prompt, "{param.project_path}") {
		t.Fatalf("derived graph prompt = %q, want {param.project_path}", prompt)
	}
}

// 发布是冻结点：图里还有 {param.<name>} 却没有对应值时，禁止写出版本。
