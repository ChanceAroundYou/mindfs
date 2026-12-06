package kanban

import (
	"context"
	"errors"
	"testing"
)

// 只挂在 Meta 里、没有草稿也没有版本的条目不是工作流：
// 导出成记录会把一条空壳带到对方机器上。
func TestExportForSyncSkipsOrphanMeta(t *testing.T) {
	store := newWorkflowStore(t.TempDir())
	ctx := context.Background()
	if err := store.UpdateMeta(ctx, "orphan", &WorkflowMeta{ID: "orphan", Name: "孤儿"}); err != nil {
		t.Fatalf("UpdateMeta: %v", err)
	}
	if _, err := store.CreateDraft(ctx, "real", "", "agent", wfDef(wfNode("a", NodeKindAgent))); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	state, err := store.ExportForSync()
	if err != nil {
		t.Fatalf("ExportForSync: %v", err)
	}
	for _, meta := range state.Metas {
		if meta.ID == "orphan" {
			t.Fatalf("孤儿元数据被导出了: %+v", state.Metas)
		}
	}
	if len(state.Metas) != 1 || state.Metas[0].ID != "real" {
		t.Fatalf("导出集合不对: %+v", state.Metas)
	}
}

func TestRemoveForSyncIsIdempotentAndCleansEverything(t *testing.T) {
	store := newWorkflowStore(t.TempDir())
	ctx := context.Background()
	draft, err := store.CreateDraft(ctx, "wf1", "", "agent", wfDef(wfNode("a", NodeKindAgent)))
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := store.PublishDraft(ctx, "wf1", draft.Revision, "agent"); err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	if err := store.UpdateMeta(ctx, "wf1", &WorkflowMeta{ID: "wf1", Name: "一号"}); err != nil {
		t.Fatalf("UpdateMeta: %v", err)
	}
	if err := store.RemoveForSync("wf1"); err != nil {
		t.Fatalf("RemoveForSync: %v", err)
	}
	state, err := store.ExportForSync()
	if err != nil {
		t.Fatalf("ExportForSync: %v", err)
	}
	if len(state.Metas)+len(state.Drafts)+len(state.Versions) != 0 {
		t.Fatalf("删完还有残留: %+v", state)
	}
	// 第二次删同一个 id 必须成功（墓碑可能被重放）。
	if err := store.RemoveForSync("wf1"); err != nil {
		t.Fatalf("重复 RemoveForSync: %v", err)
	}
}

func TestApplyVersionForSyncRejectsForeignVersionID(t *testing.T) {
	store := newWorkflowStore(t.TempDir())
	err := store.ApplyVersionForSync(WorkflowVersion{WorkflowID: "wf1", Version: "wf2:v1", Revision: "r1"})
	if err == nil {
		t.Fatalf("版本 id 归属不对也被接受了")
	}
	if errors.Is(err, ErrWorkflowVersionImmutable) {
		t.Fatalf("err = %v，这是格式错误不是不可变冲突", err)
	}
}

// 控制面同步来的新版本同样要过参数守卫：图里引用了 {param.worktree_path}
// 却没有声明（或声明为空默认值）时，必须 fail closed，且不能落库。
func TestApplyVersionForSyncRejectsUnresolvedParameterInNewVersion(t *testing.T) {
	store := newWorkflowStore(t.TempDir())
	v := WorkflowVersion{
		WorkflowID: "wf1",
		Version:    "wf1:v1",
		Revision:   "r1",
		Graph: wfDef(wfNodeWithParams("a", NodeKindAgent, map[string]any{
			"prompt": "运行在 {param.worktree_path}",
		})),
	}
	if err := store.ApplyVersionForSync(v); err == nil {
		t.Fatalf("未绑定参数的版本被接受了")
	}
	if got := workflowVersionCount(t, store); got != 0 {
		t.Fatalf("校验失败的版本被落库了: count=%d", got)
	}
}

// 畸形占位符（空名 / 未闭合）同样属于新版本必须拒绝的内容。
func TestApplyVersionForSyncRejectsMalformedParameterPlaceholderInNewVersion(t *testing.T) {
	cases := []struct {
		id     string
		prompt string
	}{
		{id: "wf1", prompt: "运行在 {param.}"},
		{id: "wf2", prompt: "运行在 {param.worktree_path"},
	}
	for _, tc := range cases {
		store := newWorkflowStore(t.TempDir())
		v := WorkflowVersion{
			WorkflowID: tc.id,
			Version:    tc.id + ":v1",
			Revision:   "r1",
			Graph: wfDef(wfNodeWithParams("a", NodeKindAgent, map[string]any{
				"prompt": tc.prompt,
			})),
		}
		if err := store.ApplyVersionForSync(v); err == nil {
			t.Fatalf("畸形占位符 %q 被接受了", tc.prompt)
		}
		if got := workflowVersionCount(t, store); got != 0 {
			t.Fatalf("畸形占位符版本被落库了: count=%d", got)
		}
	}
}

// 校验只覆盖新追加的版本：本机已有的历史未绑定版本被原样重放时必须保持
// 幂等空操作，否则每次对账都会因为老数据失败。
func TestApplyVersionForSyncAllowsIdenticalReplayOfLegacyUnboundVersion(t *testing.T) {
	store := newWorkflowStore(t.TempDir())
	v := WorkflowVersion{
		WorkflowID: "wf1",
		Version:    "wf1:v1",
		Revision:   "r1",
		Graph: wfDef(wfNodeWithParams("a", NodeKindAgent, map[string]any{
			"prompt": "历史版本运行在 {param.worktree_path}",
		})),
	}
	// 绕过参数校验直接把历史版本写进存储文件，模拟本机已有的旧数据。
	store.mu.Lock()
	f, err := store.loadLocked()
	if err != nil {
		store.mu.Unlock()
		t.Fatalf("loadLocked: %v", err)
	}
	seed := v
	f.Versions[v.Version] = &seed
	if err := store.saveLocked(f); err != nil {
		store.mu.Unlock()
		t.Fatalf("saveLocked: %v", err)
	}
	store.mu.Unlock()

	if err := store.ApplyVersionForSync(v); err != nil {
		t.Fatalf("已存版本的原样重放不应失败: %v", err)
	}
	if got := workflowVersionCount(t, store); got != 1 {
		t.Fatalf("重放不应改变版本数: count=%d", got)
	}
}

// 参数声明完整（非空默认值）的新版本应通过校验并落库。
func TestApplyVersionForSyncAppendsVersionWithBoundParameters(t *testing.T) {
	store := newWorkflowStore(t.TempDir())
	v := WorkflowVersion{
		WorkflowID: "wf1",
		Version:    "wf1:v1",
		Revision:   "r1",
		Graph: wfDef(wfNodeWithParams("a", NodeKindAgent, map[string]any{
			"prompt": "运行在 {param.worktree_path}",
		})),
		Parameters: []WorkflowParameter{
			{Name: "worktree_path", Kind: WorkflowParameterKindPath, Value: "/work/tree"},
		},
	}
	if err := store.ApplyVersionForSync(v); err != nil {
		t.Fatalf("绑定完整的版本被拒绝了: %v", err)
	}
	if got := workflowVersionCount(t, store); got != 1 {
		t.Fatalf("版本未落库: count=%d", got)
	}
}

// 本地草稿库与镜像库是数据面副本，永远不进控制面的同步投影。
func TestExportForSyncExcludesLocalAndMirrorStores(t *testing.T) {
	dir := t.TempDir()
	control := NewWorkflowStoreFile(dir, "workflows.json")
	local := NewWorkflowStoreFile(dir, "workflows.local.json")
	mirror := NewWorkflowStoreFile(dir, "workflows.mirror.json")
	ctx := context.Background()
	if _, err := local.CreateDraft(ctx, "local-wf", "", "tester", wfDef(wfNode("a", NodeKindAgent))); err != nil {
		t.Fatalf("local CreateDraft: %v", err)
	}
	if _, err := mirror.CreateDraft(ctx, "mirror-wf", "", "tester", wfDef(wfNode("b", NodeKindAgent))); err != nil {
		t.Fatalf("mirror CreateDraft: %v", err)
	}

	state, err := control.ExportForSync()
	if err != nil {
		t.Fatalf("ExportForSync: %v", err)
	}
	if n := len(state.Metas) + len(state.Drafts) + len(state.Versions); n != 0 {
		t.Fatalf("local/mirror records leaked into sync export: %#v", state)
	}
}
