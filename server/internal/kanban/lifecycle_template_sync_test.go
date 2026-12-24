package kanban

import (
	"context"
	"errors"
	"testing"

	"mindfs/server/internal/controlsync/projectref"
)

func lcTemplateSyncGraph(rootID, prompt string) WorkflowDefinition {
	return WorkflowDefinition{
		Nodes:  []WorkflowNode{{ID: "step", Name: "step", Kind: NodeKindAgent, Params: map[string]any{"prompt": prompt}}},
		RootID: rootID,
	}
}

func TestLCTemplateSyncIdentityAndScope(t *testing.T) {
	ctx := context.Background()
	store := NewWorkflowStoreAt(t.TempDir())
	seed := func(id, rootID, name, prompt string) {
		t.Helper()
		graph := lcTemplateSyncGraph(rootID, prompt)
		if _, err := store.CreateDraft(ctx, id, rootID, "tester", graph); err != nil {
			t.Fatalf("CreateDraft %s: %v", id, err)
		}
		if _, err := store.PublishDraft(ctx, id, "r1", "tester"); err != nil {
			t.Fatalf("PublishDraft %s: %v", id, err)
		}
		meta := defaultWorkflowMeta(id)
		meta.Name = name
		meta.Scope = WorkflowScopeProject
		if rootID == "" {
			meta.Scope = WorkflowScopeGlobal
		}
		if err := store.UpdateMeta(ctx, id, meta); err != nil {
			t.Fatalf("UpdateMeta %s: %v", id, err)
		}
	}
	seed("wf-build-a", "proj-a", "构建", "build for project a")
	seed("wf-build-b", "proj-b", "构建", "build for project b")
	seed("wf-release", "", "发布", "release anywhere")
	seed("wf-ghost", "proj-zz", "孤儿", "project that no local root maps to")

	list := func(rootID string, idx WorkflowProjectIndex) []string {
		t.Helper()
		metas, err := store.ListAvailableForProject(ctx, rootID, idx)
		if err != nil {
			t.Fatalf("ListAvailableForProject(%q): %v", rootID, err)
		}
		out := make([]string, 0, len(metas))
		for _, meta := range metas {
			out = append(out, meta.ID)
		}
		return out
	}
	want := func(got, expected []string) {
		t.Helper()
		if len(got) != len(expected) {
			t.Fatalf("got %v, want %v", got, expected)
		}
		for i := range got {
			if got[i] != expected[i] {
				t.Fatalf("got %v, want %v", got, expected)
			}
		}
	}

	// 同名异项目隔离：两个项目各有一条叫「构建」的定义，互不串。
	nodeA := WorkflowProjectIndex{LocalRoots: map[string]string{
		"proj-a": "/srv/proj-a", "proj-b": "/srv/proj-b",
	}}
	want(list("proj-a", nodeA), []string{"wf-build-a", "wf-release"})
	want(list("proj-b", nodeA), []string{"wf-build-b", "wf-release"})

	// 异路径同项目共享：同一个稳定项目 ID 在另一节点落在不同路径，看到的是同一份定义。
	nodeB := WorkflowProjectIndex{LocalRoots: map[string]string{"proj-a": "/home/dev/work/proj-a"}}
	want(list("proj-a", nodeB), []string{"wf-build-a", "wf-release"})

	// 稳定项目关联：ProjectRef 与本地根分离，改名别名仍解析到同一项目。
	nodeRef := WorkflowProjectIndex{
		LocalRoots: map[string]string{"proj-a": "/srv/proj-a"},
		Refs: map[string]projectref.ProjectRef{
			"proj-a": {ProjectID: "proj-a", NodeID: "node-1", RootID: "root-1", RootInstance: "ri-1", Revision: 2},
		},
		Renamed: map[string]string{"proj-old": "proj-a"},
	}
	ref, ok := nodeRef.ResolveProjectRef("proj-old")
	if !ok || ref.ProjectID != "proj-a" || ref.NodeID != "node-1" || ref.Revision != 2 {
		t.Fatalf("stable project ref = %+v ok=%v, want proj-a/node-1/rev2", ref, ok)
	}
	if local, ok := nodeRef.ResolveLocalRoot("proj-old"); !ok || local != "proj-a" {
		t.Fatalf("renamed project root = %q ok=%v, want proj-a", local, ok)
	}
	want(list("proj-a", nodeRef), []string{"wf-build-a", "wf-release"})

	// 改名迁移不丢失：项目改名后旧 ID 经 Renamed 解析到新根，定义仍在。
	renamed := WorkflowProjectIndex{
		LocalRoots: map[string]string{"proj-a2": "/srv/proj-a2"},
		Renamed:    map[string]string{"proj-a": "proj-a2"},
	}
	want(list("proj-a2", renamed), []string{"wf-build-a", "wf-release"})

	// 缺映射仅来源可见：proj-zz 在本节点没有对应根，不进候选；全局定义处处可见。
	want(list("proj-zz", nodeA), []string{"wf-release"})
	want(list("proj-a", nodeA), []string{"wf-build-a", "wf-release"})

	ghostMeta, err := store.GetMeta(ctx, "wf-ghost")
	if err != nil {
		t.Fatalf("GetMeta wf-ghost: %v", err)
	}
	if scope := WorkflowScopeOf(ghostMeta, lcTemplateSyncGraph("proj-zz", "x")); scope != WorkflowScopeProject {
		t.Fatalf("unmapped project scope = %q, want project (never global)", scope)
	}
	// 存量兼容：没有映射信息时按 ID 自身解析。
	want(list("proj-a", WorkflowProjectIndex{}), []string{"wf-build-a", "wf-release"})

	// 显式声明优先，未声明按图 root 推导；词表外的 scope 拒绝。
	if got := WorkflowScopeOf(&WorkflowMeta{Scope: WorkflowScopeGlobal}, WorkflowDefinition{RootID: "proj-a"}); got != WorkflowScopeGlobal {
		t.Fatalf("explicit global scope = %q", got)
	}
	if got := WorkflowScopeOf(&WorkflowMeta{Scope: WorkflowScopeProject}, WorkflowDefinition{}); got != WorkflowScopeProject {
		t.Fatalf("explicit project scope = %q", got)
	}
	if got := WorkflowScopeOf(nil, WorkflowDefinition{}); got != WorkflowScopeGlobal {
		t.Fatalf("undeclared empty root scope = %q, want global", got)
	}
	if got := WorkflowScopeOf(nil, WorkflowDefinition{RootID: "proj-a"}); got != WorkflowScopeProject {
		t.Fatalf("undeclared non-empty root scope = %q, want project", got)
	}
	if err := ValidateWorkflowScope("team"); err == nil {
		t.Fatal("unknown workflow scope should be rejected")
	}
	for _, scope := range []string{"", WorkflowScopeProject, WorkflowScopeGlobal} {
		if err := ValidateWorkflowScope(scope); err != nil {
			t.Fatalf("ValidateWorkflowScope(%q): %v", scope, err)
		}
	}
}

func TestLCTemplateSyncPublishAndBinding(t *testing.T) {
	ctx := context.Background()
	store := NewWorkflowStoreAt(t.TempDir())
	graph := lcTemplateSyncGraph("", "do it")
	req, err := WorkflowPublishRequest{
		WorkflowID: "wf-pub", Name: "项目定义", Scope: WorkflowScopeProject,
		Graph: graph, BaseDraftRevision: "r1",
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if _, err := store.CreateDraft(ctx, "wf-pub", "", "router", graph); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	// 项目作用域必须带根；拒绝且不改目录。
	if _, err := commitWorkflowPublish(ctx, store, req, "", "user"); !errors.Is(err, ErrWorkflowProjectRootRequired) {
		t.Fatalf("publish without project root err = %v, want ErrWorkflowProjectRootRequired", err)
	}
	if exists, err := store.WorkflowExists(ctx, "wf-pub"); err != nil || !exists {
		t.Fatalf("draft changed by rejected publish: exists=%v err=%v", exists, err)
	}

	// 全新 global 请求：绑定内容/基线，基线变化后批准失效且目录不动。
	global, err := WorkflowPublishRequest{
		WorkflowID: "wf-global-gate", Name: "全局定义", Scope: WorkflowScopeGlobal,
		Graph: lcTemplateSyncGraph("", "global prompt"),
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize global: %v", err)
	}
	bound, err := BindWorkflowPublishRequest(ctx, store, global, "")
	if err != nil {
		t.Fatalf("BindWorkflowPublishRequest: %v", err)
	}
	if bound.Binding == nil || bound.Binding.ContentDigest == "" {
		t.Fatalf("binding missing content digest: %+v", bound.Binding)
	}
	// 审批后基线被他人改动：拒绝。
	if err := store.UpdateMeta(ctx, "wf-global-gate", &WorkflowMeta{
		ID: "wf-global-gate", Name: "别人改过", Scope: WorkflowScopeGlobal, AutoSelectEnabled: true,
	}); err != nil {
		t.Fatalf("UpdateMeta baseline drift: %v", err)
	}
	if _, err := commitWorkflowPublish(ctx, store, bound, "", "user"); !errors.Is(err, ErrWorkflowPublishBindingStale) {
		t.Fatalf("commit after baseline change err = %v, want binding stale", err)
	}
	if versions := lcTemplateSyncVersions(t, store, "wf-global-gate"); len(versions) != 0 {
		t.Fatalf("stale approval still wrote versions: %+v", versions)
	}

	// 重新绑定后内容被换过也必须拒绝。
	bound, err = BindWorkflowPublishRequest(ctx, store, global, "")
	if err != nil {
		t.Fatalf("rebind: %v", err)
	}
	tampered := bound
	tampered.Graph = lcTemplateSyncGraph("", "tampered prompt")
	if _, err := commitWorkflowPublish(ctx, store, tampered, "", "user"); !errors.Is(err, ErrWorkflowPublishBindingStale) {
		t.Fatalf("tampered content err = %v, want binding stale", err)
	}

	// 合法绑定一次生效；同一批准再次提交因基线已变失效，不重复发布。
	version, err := commitWorkflowPublish(ctx, store, bound, "", "user")
	if err != nil {
		t.Fatalf("commit bound global: %v", err)
	}
	if version.Graph.RootID != "" {
		t.Fatalf("global version root = %q, want empty", version.Graph.RootID)
	}
	meta, err := store.GetMeta(ctx, "wf-global-gate")
	if err != nil || meta.Scope != WorkflowScopeGlobal {
		t.Fatalf("global meta = %+v err=%v, want scope global", meta, err)
	}
	if _, err := commitWorkflowPublish(ctx, store, bound, "", "user"); !errors.Is(err, ErrWorkflowPublishBindingStale) {
		t.Fatalf("replayed approval err = %v, want binding stale", err)
	}
	if versions := lcTemplateSyncVersions(t, store, "wf-global-gate"); len(versions) != 1 {
		t.Fatalf("replayed approval wrote extra versions: %+v", versions)
	}

	// 全局审批入口必须带绑定；项目入口免全局审批但必须有根。
	unbound := global
	unbound.Binding = nil
	if _, err := CommitApprovedGlobalWorkflowPublish(ctx, store, unbound, "user"); !errors.Is(err, ErrWorkflowGlobalApprovalRequired) {
		t.Fatalf("global without binding err = %v, want approval required", err)
	}
	if _, err := CommitApprovedGlobalWorkflowPublish(ctx, store, req, "user"); !errors.Is(err, ErrWorkflowGlobalApprovalRequired) {
		t.Fatalf("project via global entry err = %v, want approval required", err)
	}
	projectReq, err := WorkflowPublishRequest{
		WorkflowID: "wf-project-direct", Name: "项目直存", Scope: WorkflowScopeProject,
		Graph: lcTemplateSyncGraph("", "project prompt"),
	}.Normalize()
	if err != nil {
		t.Fatalf("Normalize project: %v", err)
	}
	if _, err := SaveProjectWorkflowPublish(ctx, store, projectReq, "", "user"); !errors.Is(err, ErrWorkflowProjectRootRequired) {
		t.Fatalf("project direct save without root err = %v", err)
	}
	projectVersion, err := SaveProjectWorkflowPublish(ctx, store, projectReq, "proj-a", "user")
	if err != nil {
		t.Fatalf("SaveProjectWorkflowPublish: %v", err)
	}
	if projectVersion.Graph.RootID != "proj-a" {
		t.Fatalf("project version root = %q, want proj-a", projectVersion.Graph.RootID)
	}
	projectMeta, err := store.GetMeta(ctx, "wf-project-direct")
	if err != nil || projectMeta.Scope != WorkflowScopeProject {
		t.Fatalf("project meta = %+v err=%v, want scope project", projectMeta, err)
	}
}

func lcTemplateSyncVersions(t *testing.T, store *WorkflowStore, id string) []WorkflowVersion {
	t.Helper()
	versions, err := store.ListVersions(context.Background())
	if err != nil {
		t.Fatalf("ListVersions: %v", err)
	}
	var out []WorkflowVersion
	for _, v := range versions {
		if v.WorkflowID == id {
			out = append(out, v)
		}
	}
	return out
}
