package kanban

import (
	"context"
	"errors"
	"testing"
)

func remoteAppend(id, requestID string) WorkflowVersionAppend {
	return WorkflowVersionAppend{
		WorkflowID:  id,
		Name:        "远端流程",
		Description: "from node",
		Graph:       wfDef(wfNode("a", NodeKindAgent)),
		RequestID:   requestID,
	}
}

func TestAppendPublishedVersionIsIdempotentByRequestID(t *testing.T) {
	ctx := context.Background()
	s := newWorkflowStore(t.TempDir())
	v1, err := s.AppendPublishedVersion(ctx, remoteAppend("wf-remote", "req-1"), "node:wsl-1")
	if err != nil {
		t.Fatalf("AppendPublishedVersion: %v", err)
	}
	if v1.Version != "wf-remote:v1" {
		t.Fatalf("version = %q, want wf-remote:v1", v1.Version)
	}
	if v1.PublishedBy != "node:wsl-1" {
		t.Fatalf("published_by = %q", v1.PublishedBy)
	}
	if v1.RequestID != "req-1" {
		t.Fatalf("request_id = %q", v1.RequestID)
	}
	// 同一 request_id 重放：原样返回已有版本，不追加。
	v2, err := s.AppendPublishedVersion(ctx, remoteAppend("wf-remote", "req-1"), "node:wsl-1")
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if v2.Version != v1.Version {
		t.Fatalf("replay version = %q, want %q", v2.Version, v1.Version)
	}
	if got := workflowVersionCount(t, s); got != 1 {
		t.Fatalf("版本数 = %d, want 1", got)
	}
	// 不同 request_id 追加下一个序号。
	v3, err := s.AppendPublishedVersion(ctx, remoteAppend("wf-remote", "req-2"), "node:fn")
	if err != nil {
		t.Fatalf("second append: %v", err)
	}
	if v3.Version != "wf-remote:v2" {
		t.Fatalf("second version = %q, want wf-remote:v2", v3.Version)
	}
}

func TestAppendPublishedVersionDoesNotOverwriteManualDraft(t *testing.T) {
	ctx := context.Background()
	s := newWorkflowStore(t.TempDir())
	draft, err := s.CreateDraft(ctx, "wf-shared", "", "human", wfDef(wfNode("manual", NodeKindAgent)))
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := s.AppendPublishedVersion(ctx, remoteAppend("wf-shared", "req-a"), "node:wsl-1"); err != nil {
		t.Fatalf("AppendPublishedVersion: %v", err)
	}
	after, err := s.GetDraft(ctx, "wf-shared")
	if err != nil {
		t.Fatalf("manual draft disappeared: %v", err)
	}
	if after.Revision != draft.Revision || after.Graph.Nodes[0].ID != "manual" {
		t.Fatalf("remote publish overwrote manual draft: revision=%q nodes=%+v", after.Revision, after.Graph.Nodes)
	}
}

func TestDeleteWorkflowTombstonesAndPreservesNextSeq(t *testing.T) {
	ctx := context.Background()
	s := newWorkflowStore(t.TempDir())
	draft, err := s.CreateDraft(ctx, "wf-del", "", "human", wfDef(wfNode("a", NodeKindAgent)))
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := s.PublishDraft(ctx, "wf-del", draft.Revision, "human"); err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	if err := s.DeleteWorkflow(ctx, "wf-del"); err != nil {
		t.Fatalf("DeleteWorkflow: %v", err)
	}
	if _, err := s.GetDraft(ctx, "wf-del"); !errors.Is(err, ErrDraftNotFound) {
		t.Fatalf("GetDraft after tombstone = %v, want ErrDraftNotFound", err)
	}
	if versions, _ := s.ListVersions(ctx); len(versions) != 0 {
		t.Fatalf("versions after tombstone: %+v", versions)
	}
	state, err := s.ExportForSync()
	if err != nil {
		t.Fatalf("ExportForSync: %v", err)
	}
	for _, m := range state.Metas {
		if m.ID == "wf-del" {
			t.Fatalf("tombstoned workflow still exported: %+v", m)
		}
	}
	deleted, err := s.ListDeleted(ctx)
	if err != nil {
		t.Fatalf("ListDeleted: %v", err)
	}
	if len(deleted) != 1 || deleted[0].ID != "wf-del" || deleted[0].DeletedAt.IsZero() {
		t.Fatalf("tombstones = %+v", deleted)
	}
	// NextSeq 保留：再次发布拿到 :v2，而不是复用 :v1。
	v, err := s.AppendPublishedVersion(ctx, remoteAppend("wf-del", "req-after-delete"), "node:wsl-1")
	if err != nil {
		t.Fatalf("append after tombstone: %v", err)
	}
	if v.Version != "wf-del:v2" {
		t.Fatalf("version after tombstone = %q, want wf-del:v2", v.Version)
	}
}

func TestDeletePublishedWorkflowRequiresConfirmAndOwner(t *testing.T) {
	ctx := context.Background()
	s := newWorkflowStore(t.TempDir())
	if _, err := s.AppendPublishedVersion(ctx, remoteAppend("wf-owned", "req-1"), "node:wsl-1"); err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := s.DeletePublishedWorkflow(ctx, "wf-owned", "wf-owned:v1", "wrong", "node:wsl-1"); !errors.Is(err, ErrDeleteConfirmMismatch) {
		t.Fatalf("confirm mismatch = %v, want ErrDeleteConfirmMismatch", err)
	}
	if err := s.DeletePublishedWorkflow(ctx, "wf-owned", "wf-owned:v1", "wf-owned", "node:fn"); !errors.Is(err, ErrDeleteForbidden) {
		t.Fatalf("foreign node delete = %v, want ErrDeleteForbidden", err)
	}
	if err := s.DeletePublishedWorkflow(ctx, "wf-owned", "wf-owned:v1", "wf-owned", "node:wsl-1"); err != nil {
		t.Fatalf("owner delete: %v", err)
	}
	if _, err := s.GetVersion(ctx, "wf-owned:v1"); !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("GetVersion after tombstone = %v, want ErrVersionNotFound", err)
	}
	deleted, err := s.ListDeleted(ctx)
	if err != nil {
		t.Fatalf("ListDeleted: %v", err)
	}
	if len(deleted) != 1 || deleted[0].DeletedBy != "node:wsl-1" || deleted[0].Instance != "wsl-1" {
		t.Fatalf("tombstone = %+v", deleted)
	}
}

// 删除写墓碑后，重新建草稿再发布不得复用旧版本号：墓碑保留 NextSeq 的
// 唯一意义就在这里。CreateDraft 不能把这个游标重置回 1。
func TestCreateDraftAfterTombstoneKeepsVersionNumberAdvancing(t *testing.T) {
	ctx := context.Background()
	s := newWorkflowStore(t.TempDir())
	draft, err := s.CreateDraft(ctx, "wf-reuse", "", "human", wfDef(wfNode("a", NodeKindAgent)))
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	first, err := s.PublishDraft(ctx, "wf-reuse", draft.Revision, "human")
	if err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	if first.Version != "wf-reuse:v1" {
		t.Fatalf("first publish = %q, want wf-reuse:v1", first.Version)
	}
	if err := s.DeleteWorkflow(ctx, "wf-reuse"); err != nil {
		t.Fatalf("DeleteWorkflow: %v", err)
	}
	again, err := s.CreateDraft(ctx, "wf-reuse", "", "human", wfDef(wfNode("a", NodeKindAgent)))
	if err != nil {
		t.Fatalf("re-create draft: %v", err)
	}
	second, err := s.PublishDraft(ctx, "wf-reuse", again.Revision, "human")
	if err != nil {
		t.Fatalf("re-publish: %v", err)
	}
	if second.Version != "wf-reuse:v2" {
		t.Fatalf("re-publish version = %q, want wf-reuse:v2 (NextSeq must not reset)", second.Version)
	}
}

func TestRemoveForSyncPreservesNextSeq(t *testing.T) {
	ctx := context.Background()
	s := newWorkflowStore(t.TempDir())
	draft, err := s.CreateDraft(ctx, "wf-rm", "", "human", wfDef(wfNode("a", NodeKindAgent)))
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if _, err := s.PublishDraft(ctx, "wf-rm", draft.Revision, "human"); err != nil {
		t.Fatalf("PublishDraft: %v", err)
	}
	if err := s.RemoveForSync("wf-rm"); err != nil {
		t.Fatalf("RemoveForSync: %v", err)
	}
	v, err := s.AppendPublishedVersion(ctx, remoteAppend("wf-rm", "req-after-sync-remove"), "node:wsl-1")
	if err != nil {
		t.Fatalf("append after sync remove: %v", err)
	}
	if v.Version != "wf-rm:v2" {
		t.Fatalf("version after sync remove = %q, want wf-rm:v2 (NextSeq must not roll back)", v.Version)
	}
}
