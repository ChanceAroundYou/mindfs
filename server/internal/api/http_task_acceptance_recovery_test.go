package api

import (
	"testing"

	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/mindfs"
)

func TestTaskAcceptanceRecoveryPreflight(t *testing.T) {
	ctx := t.Context()
	t.Setenv(mindfs.TestTaskDBDirEnv, t.TempDir())
	root := fs.NewRootInfo("recovery-root", "", t.TempDir())
	svc := mindfs.NewService(lcTwoRootProviderT{roots: []fs.RootInfo{root}})
	svc.SetWriterGate(mindfs.NewWriterGate())
	svc.SetApprovalUserProvider(func() string { return "fixture-user" })
	store, err := svc.TaskStoreForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	const id = "task-recovery"
	if _, err := store.CreateTask(ctx, mindfs.Task{ID: id, RootID: root.ID, Status: mindfs.StatusSuccess, WorktreeRootID: root.ID}, mindfs.TaskEvent{ID: "initial", TaskID: id, Type: "created"}); err != nil {
		t.Fatal(err)
	}
	ref := projectref.ProjectRef{NodeID: "test", RootID: root.ID, RootInstance: "private-instance", ProjectID: "private-project", Revision: 1}
	for _, key := range []string{mindfs.ProjectMainContextKey, mindfs.ProjectTaskContextKey(id)} {
		if _, err := svc.EnsureProjectContext(ctx, mindfs.EnsureProjectContextInput{RootID: root.ID, Ref: ref, ContextKey: key}); err != nil {
			t.Fatal(err)
		}
	}
	got := svc.TaskAcceptanceRecovery(ctx, root.ID, id)
	if got == nil || got.State != "completed" || got.TaskID != id {
		t.Fatalf("lost receipt: %+v", got)
	}
}
