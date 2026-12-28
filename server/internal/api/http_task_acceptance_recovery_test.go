package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

func TestTaskAcceptanceRecoveryPreflight(t *testing.T) {
	ctx := t.Context()
	t.Setenv(kanban.TestTaskDBDirEnv, t.TempDir())
	root := fs.NewRootInfo("recovery-root", "", t.TempDir())
	svc := kanban.NewService(lcTwoRootProviderT{roots: []fs.RootInfo{root}})
	svc.SetWriterGate(kanban.NewWriterGate())
	svc.SetApprovalUserProvider(func() string { return "fixture-user" })
	h := (&HTTPHandler{AppContext: &AppContext{Kanban: svc}}).Routes()
	store, err := svc.TaskStoreForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	const id = "task-recovery"
	if _, err := store.CreateTask(ctx, kanban.Task{ID: id, RootID: root.ID, Status: kanban.StatusSuccess, WorktreeRootID: root.ID}, kanban.TaskEvent{ID: "initial", TaskID: id, Type: "created"}); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		rec := doReq(t, h, http.MethodGet, "/api/tasks/"+id+"/project-pilot-preflight?root_id="+root.ID, "")
		var data struct {
			Recovery *struct {
				State string `json:"state"`
				Task  string `json:"task_id"`
			} `json:"recovery"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &data) != nil || (data.Recovery != nil) != want || want && (data.Recovery.State != "completed" || data.Recovery.Task != id) {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	check(false)
	ref := projectref.ProjectRef{NodeID: "test", RootID: root.ID, RootInstance: "private-instance", ProjectID: "private-project", Revision: 1}
	for _, key := range []string{kanban.ProjectMainContextKey, kanban.ProjectTaskContextKey(id)} {
		if _, err := svc.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{RootID: root.ID, Ref: ref, ContextKey: key}); err != nil {
			t.Fatal(err)
		}
	}
	check(true)
}
