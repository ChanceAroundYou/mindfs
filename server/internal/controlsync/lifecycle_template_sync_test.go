package controlsync

import (
	"context"
	"errors"
	"os"
	"sort"
	"strings"
	"testing"

	"mindfs/server/internal/kanban"
)

func lcTemplateSyncGraph(prompt string) kanban.WorkflowDefinition {
	return kanban.WorkflowDefinition{Nodes: []kanban.WorkflowNode{
		{ID: "a", Name: "a", Kind: kanban.NodeKindAgent, Params: map[string]any{"prompt": prompt}},
	}}
}

func TestLCTemplateSyncIdentityCanonicalAndPromotion(t *testing.T) {
	ctx := context.Background()
	source := newWorkflowSyncStore(t)
	graph := lcTemplateSyncGraph("hi")
	if _, err := source.CreateDraft(ctx, "wf-proj", "proj-a", "agent", graph); err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := source.PublishDraft(ctx, "wf-proj", "r1", "agent"); err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	if err := source.UpdateMeta(ctx, "wf-proj", &kanban.WorkflowMeta{
		ID: "wf-proj", Name: "项目定义", Scope: kanban.WorkflowScopeProject, AutoSelectEnabled: true,
	}); err != nil {
		t.Fatalf("UpdateMeta: %v", err)
	}
	// 只保存模板（canonical Workflows 表）的定义也必须进入同步投影。
	template, err := source.SaveWorkflowTemplate(ctx, "", "", "全局模板", "author", lcTemplateSyncGraph("模板内容"), nil, &kanban.WorkflowMeta{
		ID: "", Name: "全局模板", Scope: kanban.WorkflowScopeGlobal, AutoSelectEnabled: true,
	})
	if err != nil {
		t.Fatalf("SaveWorkflowTemplate: %v", err)
	}
	snapshot := workflowSnapshot(t, source)
	templateKey := "wf:" + template.ID + ":canonical"
	templateRec, ok := findRecord(snapshot, templateKey)
	if !ok {
		t.Fatalf("canonical template record %q missing from snapshot: %v", templateKey, recordKeys(snapshot))
	}

	target := newWorkflowSyncStore(t)
	domain := NewWorkflowsDomain(target)
	for _, rec := range snapshot {
		if err := domain.Apply(ctx, rec); err != nil {
			t.Fatalf("Apply(%s): %v", rec.Key, err)
		}
	}
	index := kanban.WorkflowProjectIndex{LocalRoots: map[string]string{"proj-a": "/srv/proj-a"}}
	for rootID, want := range map[string][]string{
		"proj-a": {"wf-proj", template.ID},
		"proj-b": {template.ID},
	} {
		metas, err := target.ListAvailableForProject(ctx, rootID, index)
		if err != nil {
			t.Fatalf("ListAvailableForProject(%q): %v", rootID, err)
		}
		got := make([]string, 0, len(metas))
		for _, meta := range metas {
			got = append(got, meta.ID)
		}
		sort.Strings(got)
		sort.Strings(want)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("project %q sees %v, want %v", rootID, got, want)
		}
	}
	meta, err := target.GetMeta(ctx, "wf-proj")
	if err != nil || meta.Scope != kanban.WorkflowScopeProject {
		t.Fatalf("synced project meta = %+v err=%v", meta, err)
	}
	versions, err := target.ListVersions(ctx)
	if err != nil || len(versions) != 1 || versions[0].Graph.RootID != "proj-a" {
		t.Fatalf("synced versions = %+v err=%v", versions, err)
	}
	syncedTemplate, err := target.GetWorkflow(ctx, template.ID)
	if err != nil {
		t.Fatalf("Target GetWorkflow canonical: %v", err)
	}
	if syncedTemplate.Revision != template.Revision || kanban.WorkflowGraphHash(syncedTemplate.Graph) != kanban.WorkflowGraphHash(template.Graph) {
		t.Fatalf("canonical template mismatch: got=%+v want=%+v", syncedTemplate, template)
	}
	templateMeta, err := target.GetMeta(ctx, template.ID)
	if err != nil || templateMeta.Scope != kanban.WorkflowScopeGlobal || templateMeta.Name != "全局模板" {
		t.Fatalf("synced template meta = %+v err=%v", templateMeta, err)
	}

	// 重复导入同一份投影：文件字节不变。
	beforePath := target.Path()
	beforeBytes, err := readFileForTemplateSync(t, beforePath)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	for _, rec := range snapshot {
		if err := domain.Apply(ctx, rec); err != nil {
			t.Fatalf("duplicate Apply(%s): %v", rec.Key, err)
		}
	}
	afterBytes, err := readFileForTemplateSync(t, beforePath)
	if err != nil {
		t.Fatalf("read target again: %v", err)
	}
	if string(afterBytes) != string(beforeBytes) {
		t.Fatal("duplicate template import rewrote the workflow store")
	}

	// 提升全局：项目定义不得被一条声明 global 的 meta 改写作用域。
	promoted, err := newRecord(DomainWorkflows, "wf:wf-proj:meta", kanban.WorkflowMeta{
		ID: "wf-proj", Name: "项目定义", Scope: kanban.WorkflowScopeGlobal, AutoSelectEnabled: true,
	})
	if err != nil {
		t.Fatalf("newRecord: %v", err)
	}
	if err := domain.Apply(ctx, promoted); err == nil || !strings.Contains(err.Error(), "promote") {
		t.Fatalf("promotion err = %v, want refused with promotion message", err)
	}
	after, err := target.GetMeta(ctx, "wf-proj")
	if err != nil || after.Scope != kanban.WorkflowScopeProject {
		t.Fatalf("scope changed by rejected promotion: %+v err=%v", after, err)
	}
	// 词表外的作用域一律拒绝。
	bad, err := newRecord(DomainWorkflows, "wf:wf-bad:meta", kanban.WorkflowMeta{ID: "wf-bad", Name: "坏", Scope: "team"})
	if err != nil {
		t.Fatalf("newRecord: %v", err)
	}
	if err := domain.Apply(ctx, bad); err == nil || !strings.Contains(err.Error(), "scope") {
		t.Fatalf("unknown scope err = %v, want scope rejection", err)
	}
	// 更新后的 canonical 模板同步到目标并推进 revision。
	updated, err := source.SaveWorkflowTemplate(ctx, template.ID, template.Revision, "全局模板", "author", lcTemplateSyncGraph("模板新版"), nil, nil)
	if err != nil {
		t.Fatalf("update template: %v", err)
	}
	updatedRec, ok := findRecord(workflowSnapshot(t, source), templateKey)
	if !ok {
		t.Fatalf("updated canonical record missing")
	}
	if err := domain.Apply(ctx, updatedRec); err != nil {
		t.Fatalf("Apply updated canonical: %v", err)
	}
	gotUpdated, err := target.GetWorkflow(ctx, template.ID)
	if err != nil || gotUpdated.Revision != updated.Revision || kanban.WorkflowGraphHash(gotUpdated.Graph) != kanban.WorkflowGraphHash(updated.Graph) {
		t.Fatalf("target template not updated: %+v err=%v", gotUpdated, err)
	}
	_ = templateRec
}

func readFileForTemplateSync(t *testing.T, path string) ([]byte, error) {
	t.Helper()
	return os.ReadFile(path)
}

func lcWorkflowPushFixture(t *testing.T) (*kanban.WorkflowStore, *kanban.WorkflowStore, *Store, *WorkflowsDomain, *WorkflowsDomain, *Capturer, *Pusher, *Registry) {
	t.Helper()
	primaryWorkflows := kanban.NewWorkflowStoreAt(t.TempDir())
	edgeWorkflows := kanban.NewWorkflowStoreAt(t.TempDir())
	primaryStore := openTestStore(t)
	primaryDomain := NewWorkflowsDomain(primaryWorkflows)
	edgeDomain := NewWorkflowsDomain(edgeWorkflows)
	registry, err := NewRegistry(primaryDomain)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	capturer, err := NewCapturer(primaryStore, registry, "primary")
	if err != nil {
		t.Fatalf("NewCapturer: %v", err)
	}
	pusher, err := NewPusher(primaryStore, registry, capturer)
	if err != nil {
		t.Fatalf("NewPusher: %v", err)
	}
	return primaryWorkflows, edgeWorkflows, primaryStore, primaryDomain, edgeDomain, capturer, pusher, registry
}

func lcCaptureWorkflows(t *testing.T, capturer *Capturer) {
	t.Helper()
	if _, err := capturer.CaptureDomain(context.Background(), DomainWorkflows); err != nil {
		t.Fatalf("CaptureDomain: %v", err)
	}
}

func lcApplySnapshot(t *testing.T, domain *WorkflowsDomain, records []Record) {
	t.Helper()
	for _, rec := range records {
		if err := domain.Apply(context.Background(), rec); err != nil {
			t.Fatalf("Apply(%s): %v", rec.Key, err)
		}
	}
}

func TestLCTemplateSyncOfflineConflictAndDeleteReconnect(t *testing.T) {
	ctx := context.Background()
	primaryWF, edgeWF, primaryStore, _, edgeDomain, capturer, pusher, registry := lcWorkflowPushFixture(t)

	if _, err := primaryWF.CreateDraft(ctx, "wf-conflict", "proj-a", "author", lcTemplateSyncGraph("base")); err != nil {
		t.Fatalf("CreateDraft conflict: %v", err)
	}
	if _, err := primaryWF.PublishDraft(ctx, "wf-conflict", "r1", "author"); err != nil {
		t.Fatalf("PublishDraft conflict: %v", err)
	}
	if err := primaryWF.UpdateMeta(ctx, "wf-conflict", &kanban.WorkflowMeta{
		ID: "wf-conflict", Name: "基线", Scope: kanban.WorkflowScopeProject, AutoSelectEnabled: true,
	}); err != nil {
		t.Fatalf("UpdateMeta conflict: %v", err)
	}
	lcCaptureWorkflows(t, capturer)
	baseline := workflowSnapshot(t, primaryWF)
	lcApplySnapshot(t, edgeDomain, baseline)
	baselineRecs := map[string]Record{}
	for _, rec := range baseline {
		baselineRecs[rec.Key] = rec
	}

	// 双边离线编辑同一条草稿与元数据。
	edgeDraft, err := edgeWF.UpdateDraft(ctx, "wf-conflict", "r1", "edge", lcTemplateSyncGraph("edge change"))
	if err != nil {
		t.Fatalf("edge UpdateDraft: %v", err)
	}
	if err := edgeWF.UpdateMeta(ctx, "wf-conflict", &kanban.WorkflowMeta{
		ID: "wf-conflict", Name: "边缘改名", Scope: kanban.WorkflowScopeProject, AutoSelectEnabled: true,
	}); err != nil {
		t.Fatalf("edge UpdateMeta: %v", err)
	}
	if _, err := primaryWF.UpdateDraft(ctx, "wf-conflict", "r1", "primary", lcTemplateSyncGraph("primary change")); err != nil {
		t.Fatalf("primary UpdateDraft: %v", err)
	}
	if err := primaryWF.UpdateMeta(ctx, "wf-conflict", &kanban.WorkflowMeta{
		ID: "wf-conflict", Name: "主控改名", Scope: kanban.WorkflowScopeProject, AutoSelectEnabled: true,
	}); err != nil {
		t.Fatalf("primary UpdateMeta: %v", err)
	}
	lcCaptureWorkflows(t, capturer)
	edgeLatest := map[string]Record{}
	for _, rec := range workflowSnapshot(t, edgeWF) {
		edgeLatest[rec.Key] = rec
	}
	draftRec := edgeLatest["wf:wf-conflict:draft"]
	metaRec := edgeLatest["wf:wf-conflict:meta"]
	if draftRec.Payload == nil || metaRec.Payload == nil {
		t.Fatalf("edge snapshot missing draft/meta: %+v", edgeLatest)
	}
	changes := []PushChange{
		{ChangeID: "edge-draft", Domain: DomainWorkflows, Key: draftRec.Key, BaseHash: baselineRecs[draftRec.Key].Hash, Payload: draftRec.Payload},
		{ChangeID: "edge-meta", Domain: DomainWorkflows, Key: metaRec.Key, BaseHash: baselineRecs[metaRec.Key].Hash, Payload: metaRec.Payload},
	}
	batch, err := pusher.Push(ctx, PushRequest{InstanceID: "edge", Changes: changes})
	if err != nil {
		t.Fatalf("Push conflict batch: %v", err)
	}
	if len(batch.Results) != 2 {
		t.Fatalf("conflict results = %+v", batch.Results)
	}
	for _, result := range batch.Results {
		if result.Status != PushConflict || result.ConflictID == "" {
			t.Fatalf("expected conflict with id, got %+v", result)
		}
	}
	primaryDraft, err := primaryWF.GetDraft(ctx, "wf-conflict")
	if err != nil || primaryDraft.Graph.Nodes[0].Params["prompt"] != "primary change" {
		t.Fatalf("primary draft overwritten on conflict: %+v err=%v", primaryDraft, err)
	}
	primaryMeta, err := primaryWF.GetMeta(ctx, "wf-conflict")
	if err != nil || primaryMeta.Name != "主控改名" || primaryMeta.Scope != kanban.WorkflowScopeProject {
		t.Fatalf("primary meta overwritten on conflict: %+v err=%v", primaryMeta, err)
	}
	edgeDraftAfter, err := edgeWF.GetDraft(ctx, "wf-conflict")
	if err != nil || edgeDraftAfter.Revision != edgeDraft.Revision || edgeDraftAfter.Graph.Nodes[0].Params["prompt"] != "edge change" {
		t.Fatalf("edge offline draft lost: %+v err=%v", edgeDraftAfter, err)
	}
	resolver, err := NewResolver(primaryStore, registry, capturer)
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	conflicts, err := resolver.List(ctx)
	if err != nil {
		t.Fatalf("List conflicts: %v", err)
	}
	if len(conflicts) != 2 {
		t.Fatalf("conflicts = %d, want 2 (draft+meta)", len(conflicts))
	}
	foundDraftConflict := false
	for _, view := range conflicts {
		if view.Domain != DomainWorkflows || view.Key != "wf:wf-conflict:draft" {
			continue
		}
		foundDraftConflict = true
		if !strings.Contains(string(view.Local), "primary change") || !strings.Contains(string(view.Remote), "edge change") {
			t.Fatalf("conflict lost one side: local=%s remote=%s", view.Local, view.Remote)
		}
	}
	if !foundDraftConflict {
		t.Fatalf("draft conflict not listed: %+v", conflicts)
	}

	// 删除重连：主控删除并传播；旧基线记录迟到重放不得复活定义、草稿或版本。
	if _, err := primaryWF.CreateDraft(ctx, "wf-del", "proj-a", "author", lcTemplateSyncGraph("old")); err != nil {
		t.Fatalf("CreateDraft delete: %v", err)
	}
	if _, err := primaryWF.PublishDraft(ctx, "wf-del", "r1", "author"); err != nil {
		t.Fatalf("PublishDraft delete: %v", err)
	}
	if _, err := primaryWF.UpdateDraft(ctx, "wf-del", "r1", "author", lcTemplateSyncGraph("old2")); err != nil {
		t.Fatalf("UpdateDraft delete: %v", err)
	}
	if err := primaryWF.UpdateMeta(ctx, "wf-del", &kanban.WorkflowMeta{
		ID: "wf-del", Name: "待删", Scope: kanban.WorkflowScopeProject, AutoSelectEnabled: true,
	}); err != nil {
		t.Fatalf("UpdateMeta delete: %v", err)
	}
	deleteBaseline := workflowSnapshot(t, primaryWF)
	lcApplySnapshot(t, edgeDomain, deleteBaseline)
	if err := primaryWF.DeleteWorkflow(ctx, "wf-del"); err != nil {
		t.Fatalf("DeleteWorkflow: %v", err)
	}
	// 删除只在 meta 上传播墓碑；草稿/版本墓碑是无操作。
	deletedMeta := false
	for _, rec := range deleteBaseline {
		if rec.Key != "wf:wf-del:meta" {
			continue
		}
		deletedMeta = true
		if err := edgeDomain.Apply(ctx, Record{Domain: DomainWorkflows, Key: rec.Key, Deleted: true}); err != nil {
			t.Fatalf("Apply deleted meta to edge: %v", err)
		}
	}
	if !deletedMeta {
		t.Fatal("delete baseline missing meta record")
	}
	if _, err := edgeWF.GetMeta(ctx, "wf-del"); !errors.Is(err, kanban.ErrWorkflowMetaNotFound) {
		t.Fatalf("edge meta after tombstone err = %v, want ErrWorkflowMetaNotFound", err)
	}
	if _, err := edgeWF.GetDraft(ctx, "wf-del"); !errors.Is(err, kanban.ErrDraftNotFound) {
		t.Fatalf("edge draft after tombstone err = %v, want ErrDraftNotFound", err)
	}
	if _, err := edgeWF.GetVersion(ctx, "wf-del:v1"); !errors.Is(err, kanban.ErrVersionNotFound) {
		t.Fatalf("edge version after tombstone err = %v, want ErrVersionNotFound", err)
	}
	// 主控与边缘都拒绝旧基线重放：meta/draft/version 不复活。
	for _, target := range []*kanban.WorkflowStore{primaryWF, edgeWF} {
		domain := NewWorkflowsDomain(target)
		for _, rec := range deleteBaseline {
			if rec.Key == "wf:wf-del:meta" || rec.Key == "wf:wf-del:draft" || rec.Key == "wf:wf-del:version:1" {
				if err := domain.Apply(ctx, rec); err != nil {
					t.Fatalf("stale replay %s on target: %v", rec.Key, err)
				}
			}
		}
		if _, err := target.GetMeta(ctx, "wf-del"); !errors.Is(err, kanban.ErrWorkflowMetaNotFound) {
			t.Fatalf("stale replay resurrected meta: err=%v", err)
		}
		if _, err := target.GetDraft(ctx, "wf-del"); !errors.Is(err, kanban.ErrDraftNotFound) {
			t.Fatalf("stale replay resurrected draft: err=%v", err)
		}
		if _, err := target.GetVersion(ctx, "wf-del:v1"); !errors.Is(err, kanban.ErrVersionNotFound) {
			t.Fatalf("stale replay resurrected version: err=%v", err)
		}
		state, err := target.ExportForSync()
		if err != nil {
			t.Fatalf("ExportForSync: %v", err)
		}
		for _, meta := range state.Metas {
			if meta.ID == "wf-del" {
				t.Fatalf("tombstoned workflow still exported: %+v", meta)
			}
		}
	}

	// 删除后重新发布（新版本号）是合法的新内容；旧版本仍被墓碑拦住。
	reborn, err := primaryWF.AppendPublishedVersion(ctx, kanban.WorkflowVersionAppend{
		WorkflowID: "wf-del", Name: "重生", Graph: lcTemplateSyncGraph("new version"), RequestID: "req-reborn",
	}, "node:edge")
	if err != nil {
		t.Fatalf("AppendPublishedVersion reborn: %v", err)
	}
	if reborn.Version != "wf-del:v2" {
		t.Fatalf("reborn version = %q, want wf-del:v2", reborn.Version)
	}
	rebornSnapshot := workflowSnapshot(t, primaryWF)
	lcApplySnapshot(t, edgeDomain, rebornSnapshot)
	gotMeta, err := edgeWF.GetMeta(ctx, "wf-del")
	if err != nil || gotMeta.Name != "重生" {
		t.Fatalf("reborn meta on edge = %+v err=%v", gotMeta, err)
	}
	gotVersion, err := edgeWF.GetVersion(ctx, "wf-del:v2")
	if err != nil || gotVersion.Graph.Nodes[0].Params["prompt"] != "new version" {
		t.Fatalf("reborn version on edge = %+v err=%v", gotVersion, err)
	}
	if _, err := edgeWF.GetDraft(ctx, "wf-del"); !errors.Is(err, kanban.ErrDraftNotFound) {
		t.Fatalf("deleted draft came back with reborn version: %v", err)
	}
	// 墓碑之后的新版本可再次同步，重复导入字节不变。
	edgePath := edgeWF.Path()
	beforeBytes, err := readFileForTemplateSync(t, edgePath)
	if err != nil {
		t.Fatalf("read edge store: %v", err)
	}
	lcApplySnapshot(t, edgeDomain, rebornSnapshot)
	afterBytes, err := readFileForTemplateSync(t, edgePath)
	if err != nil {
		t.Fatalf("read edge store again: %v", err)
	}
	if string(afterBytes) != string(beforeBytes) {
		t.Fatal("duplicate reborn import rewrote edge workflow store")
	}
}
