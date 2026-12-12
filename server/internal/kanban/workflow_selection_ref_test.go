package kanban

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

// 裸 ID（选择器只回传 workflow id，不带 :vN/:draft-rN）必须能在只有本地草稿的
// 执行节点上解析到最新草稿，而不是 ErrVersionNotFound。
func TestResolveWorkflowVersionBareIDUsesLatestDraft(t *testing.T) {
	ctx := context.Background()
	f, local := setupLocalDraftActivityService(t)
	// 控制面草稿库同 ID 也有一份 r1：本地库必须压过它（本地排第一）。
	if _, err := f.workflows.CreateDraft(ctx, "wf-local", "", "tester", wfDef(wfNode("control-r1", NodeKindAgent))); err != nil {
		t.Fatalf("control CreateDraft: %v", err)
	}
	if _, err := local.CreateDraft(ctx, "wf-local", "", "tester", wfDef(wfNode("draft-r1", NodeKindAgent))); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := local.UpdateDraft(ctx, "wf-local", "r1", "tester", wfDef(wfNode("draft-r2", NodeKindAgent))); err != nil {
		t.Fatalf("UpdateDraft: %v", err)
	}

	id := "wf-local"
	v, err := f.service.resolveWorkflowVersion(ctx, "跑草稿", CommentWorkflowChoiceSpecified, &id)
	if err != nil {
		t.Fatalf("resolve bare draft-only id: %v", err)
	}
	if v.Version != "wf-local:draft-r2" {
		t.Fatalf("resolved version = %q, want latest draft wf-local:draft-r2", v.Version)
	}
	if v.WorkflowID != "wf-local" || v.Revision != "r2" {
		t.Fatalf("resolved snapshot = %+v, want wf-local r2", v)
	}
	if len(v.Graph.Nodes) != 1 || v.Graph.Nodes[0].ID != "draft-r2" {
		t.Fatalf("resolved graph = %#v, want latest draft snapshot", v.Graph)
	}
}

// controller/edge 上草稿只存在于控制面库：显式 "<id>:draft-rN" 必须回退到
// 控制面草稿库（与 API 的 workflowDraftReadStores 读序一致），而不是只认本地库。
func TestResolveWorkflowVersionExplicitDraftFallsBackToControlStore(t *testing.T) {
	ctx := context.Background()
	f, _ := setupLocalDraftActivityService(t)
	if _, err := f.workflows.CreateDraft(ctx, "wf-control", "", "tester", wfDef(wfNode("control-r1", NodeKindAgent))); err != nil {
		t.Fatalf("control CreateDraft: %v", err)
	}

	ref := "wf-control:draft-r1"
	v, err := f.service.resolveWorkflowVersion(ctx, "跑控制面草稿", CommentWorkflowChoiceSpecified, &ref)
	if err != nil {
		t.Fatalf("resolve explicit control draft: %v", err)
	}
	if v.Version != ref || v.WorkflowID != "wf-control" || v.Revision != "r1" {
		t.Fatalf("resolved = %+v, want %s wf-control r1", v, ref)
	}
	if len(v.Graph.Nodes) != 1 || v.Graph.Nodes[0].ID != "control-r1" {
		t.Fatalf("resolved graph = %#v, want control draft snapshot", v.Graph)
	}
}

// 没有任何发布版本、本地库为空时，裸 ID 必须回退到控制面草稿库的最新草案。
func TestResolveWorkflowVersionBareIDFallsBackToControlStoreDraft(t *testing.T) {
	ctx := context.Background()
	f, _ := setupLocalDraftActivityService(t)
	if _, err := f.workflows.CreateDraft(ctx, "wf-control", "", "tester", wfDef(wfNode("control-r1", NodeKindAgent))); err != nil {
		t.Fatalf("control CreateDraft: %v", err)
	}

	id := "wf-control"
	v, err := f.service.resolveWorkflowVersion(ctx, "跑控制面草稿", CommentWorkflowChoiceSpecified, &id)
	if err != nil {
		t.Fatalf("resolve bare control draft: %v", err)
	}
	if v.Version != "wf-control:draft-r1" || v.WorkflowID != "wf-control" || v.Revision != "r1" {
		t.Fatalf("resolved = %+v, want wf-control:draft-r1", v)
	}
	if len(v.Graph.Nodes) != 1 || v.Graph.Nodes[0].ID != "control-r1" {
		t.Fatalf("resolved graph = %#v, want control draft snapshot", v.Graph)
	}
}

// 既有草稿又有发布版本时，裸 ID 仍解析到最新发布版本；本地草稿不得顶替。
func TestResolveWorkflowVersionPrefersPublishedVersionForBareID(t *testing.T) {
	ctx := context.Background()
	f, local := setupLocalDraftActivityService(t)
	if _, err := f.workflows.CreateDraft(ctx, "wf-mixed", "", "tester", wfDef(wfNode("published-node", NodeKindAgent))); err != nil {
		t.Fatalf("control CreateDraft: %v", err)
	}
	if _, err := f.workflows.PublishDraft(ctx, "wf-mixed", "r1", "tester"); err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	if _, err := local.CreateDraft(ctx, "wf-mixed", "", "tester", wfDef(wfNode("local-r1", NodeKindAgent))); err != nil {
		t.Fatalf("local CreateDraft: %v", err)
	}
	if _, err := local.UpdateDraft(ctx, "wf-mixed", "r1", "tester", wfDef(wfNode("local-r2", NodeKindAgent))); err != nil {
		t.Fatalf("local UpdateDraft: %v", err)
	}

	id := "wf-mixed"
	v, err := f.service.resolveWorkflowVersion(ctx, "跑已发布流程", CommentWorkflowChoiceSpecified, &id)
	if err != nil {
		t.Fatalf("resolve bare mixed id: %v", err)
	}
	if v.Version != "wf-mixed:v1" {
		t.Fatalf("resolved version = %q, want published wf-mixed:v1", v.Version)
	}
	if len(v.Graph.Nodes) != 1 || v.Graph.Nodes[0].ID != "published-node" {
		t.Fatalf("resolved graph = %#v, want published snapshot", v.Graph)
	}
}

// 显式 "<id>:draft-rN" 与 "<id>:vN" 引用的行为保持不变：draft 引用锁定到对应
// 修订（过期即失败），不会被裸 ID 的发布版优先或草稿回退改写。
func TestResolveWorkflowVersionExplicitDraftReferenceStaysPinned(t *testing.T) {
	ctx := context.Background()
	f, local := setupLocalDraftActivityService(t)
	if _, err := f.workflows.CreateDraft(ctx, "wf-pin", "", "tester", wfDef(wfNode("published-node", NodeKindAgent))); err != nil {
		t.Fatalf("control CreateDraft: %v", err)
	}
	if _, err := f.workflows.PublishDraft(ctx, "wf-pin", "r1", "tester"); err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	if _, err := local.CreateDraft(ctx, "wf-pin", "", "tester", wfDef(wfNode("draft-r1", NodeKindAgent))); err != nil {
		t.Fatalf("local CreateDraft: %v", err)
	}
	if _, err := local.UpdateDraft(ctx, "wf-pin", "r1", "tester", wfDef(wfNode("draft-r2", NodeKindAgent))); err != nil {
		t.Fatalf("local UpdateDraft: %v", err)
	}

	ref := "wf-pin:draft-r2"
	v, err := f.service.resolveWorkflowVersion(ctx, "跑显式草稿", CommentWorkflowChoiceSpecified, &ref)
	if err != nil {
		t.Fatalf("resolve explicit draft ref: %v", err)
	}
	if v.Version != ref || v.Revision != "r2" {
		t.Fatalf("explicit draft resolved = %+v, want %s", v, ref)
	}
	if len(v.Graph.Nodes) != 1 || v.Graph.Nodes[0].ID != "draft-r2" {
		t.Fatalf("explicit draft graph = %#v, want draft-r2", v.Graph)
	}

	// 本地推进到 r2、控制面停在 r1 之后，显式 r2 命中本地草稿；两边都不存在的
	// 修订（r9）仍按过期处理，不得回落到发布版本。
	stale := "wf-pin:draft-r9"
	if _, err := f.service.resolveWorkflowVersion(ctx, "跑旧草稿", CommentWorkflowChoiceSpecified, &stale); !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("stale explicit draft err = %v, want ErrVersionNotFound", err)
	}

	// 显式发布版本引用原样解析。
	published := "wf-pin:v1"
	got, err := f.service.resolveWorkflowVersion(ctx, "跑发布版", CommentWorkflowChoiceSpecified, &published)
	if err != nil {
		t.Fatalf("resolve explicit published ref: %v", err)
	}
	if got.Version != published {
		t.Fatalf("explicit published resolved = %q, want %q", got.Version, published)
	}
}

// 本地草稿库读不下来时必须把 store 错误报出去，不能伪装成版本不存在。
func TestResolveWorkflowVersionBareIDSurfacesLocalStoreError(t *testing.T) {
	ctx := context.Background()
	f, local := setupLocalDraftActivityService(t)
	if err := os.WriteFile(local.pathLocked(), []byte(`{"Drafts":`), 0o644); err != nil {
		t.Fatalf("corrupt local store: %v", err)
	}

	id := "wf-broken"
	_, err := f.service.resolveWorkflowVersion(ctx, "跑坏库", CommentWorkflowChoiceSpecified, &id)
	if err == nil {
		t.Fatal("resolve with corrupt local store: want error")
	}
	if errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("store error was swallowed as ErrVersionNotFound: %v", err)
	}
}

// 顺序钉住：本地有草稿、发布版要经 pull-through 才能看到时，裸 ID 必须先选
// 发布版。若草稿回退被挪到拉取重试之前，这个测试会失败。
func TestResolveWorkflowVersionBareIDPrefersPulledPublishedVersion(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	control := newWorkflowStore(t.TempDir())
	local := NewWorkflowStoreFile(dir, "workflows.local.json")
	mirror := NewWorkflowStoreFile(dir, "workflows.mirror.json")
	svc := NewActivityService(nil, control, NewWorkflowRecommender(mirror, nil))
	svc.SetWorkflowSources(local, mirror)
	src := &fakeWorkflowRemote{catalog: remoteCatalog()}
	svc.SetWorkflowRemote(NewWorkflowRemotePuller(src, mirror, nil, time.Minute))

	// 本地草稿与远端发布版同 ID：裸 ID 必须选远端 wf-remote:v1。
	if _, err := local.CreateDraft(ctx, "wf-remote", "", "tester", wfDef(wfNode("local-draft", NodeKindAgent))); err != nil {
		t.Fatalf("local CreateDraft: %v", err)
	}

	id := "wf-remote"
	v, err := svc.resolveWorkflowVersion(ctx, "跑既有发布版", CommentWorkflowChoiceSpecified, &id)
	if err != nil {
		t.Fatalf("resolve bare id with pulled published version: %v", err)
	}
	if v.Version != "wf-remote:v1" {
		t.Fatalf("resolved version = %q, want pulled published wf-remote:v1 (not local draft)", v.Version)
	}
	if len(v.Graph.Nodes) != 1 || v.Graph.Nodes[0].ID != "a" {
		t.Fatalf("resolved graph = %#v, want remote published snapshot", v.Graph)
	}
	if src.callCount() == 0 {
		t.Fatal("published version was not pulled from the remote")
	}
}
