package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"mindfs/server/internal/controlsync/projectref"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
)

func TestTaskProjectPilotPreflight(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	t.Setenv(kanban.TestTaskDBDirEnv, dir)
	roots := []fs.RootInfo{fs.NewRootInfo("root-a", "", t.TempDir()), fs.NewRootInfo("root-b", "", t.TempDir())}
	svc := kanban.NewService(lcTwoRootProviderT{roots: roots})
	svc.SetWriterGate(kanban.NewWriterGate())
	provider := &fakeWorkspaceProvider{primary: "primary", contexts: map[string]*AppContext{
		"primary": {Kanban: svc},
		"other":   {Kanban: kanban.NewService(lcTwoRootProviderT{roots: roots[1:]})},
	}}
	h := NewScopedRouter(provider, func(app *AppContext) http.Handler {
		return (&HTTPHandler{AppContext: app}).Routes()
	})
	store, err := svc.TaskStoreForRoot("root-a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTask(ctx, kanban.Task{ID: "t1", RootID: "root-a", Status: kanban.StatusPending, WorktreeRootID: "root-a"},
		kanban.TaskEvent{ID: "e1", TaskID: "t1", Type: "created"}); err != nil {
		t.Fatal(err)
	}

	// 先初始化领域层的惰性 schema，再通过同一条独立连接检查所有业务表均没有提交。
	if _, err := svc.ProjectPilotPreflight(ctx, "root-a", "t1"); err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(dir, "*", "task-kanban.db"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("isolated db: %v %v", paths, err)
	}
	db, err := sql.Open("sqlite", "file:"+paths[0]+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	version := func() int {
		t.Helper()
		var n int
		if err := conn.QueryRowContext(ctx, "PRAGMA data_version").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const path = "/api/tasks/t1/project-pilot-preflight"
	const target = path + "?root_id=root-a"
	check := func(url string, want map[string]any) {
		t.Helper()
		before := version()
		rec := doReq(t, h, http.MethodGet, url, "")
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("cacheable preflight response: %v", rec.Header())
		}
		var got map[string]any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
			t.Fatalf("GET %s status=%d body=%s", url, rec.Code, rec.Body)
		}
		if want["explicit_pilot"] == true {
			reason, ok := got["pilot_reason"].(string)
			if !ok || (want["eligible"] == true && reason != "") || (want["eligible"] == false && reason == "") {
				t.Fatalf("pilot reason: %v", got)
			}
			delete(got, "pilot_reason")
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("GET %s status=%d body=%s want=%v", url, rec.Code, rec.Body, want)
		}
		if after := version(); after != before {
			t.Fatalf("preflight wrote state: data_version %d -> %d", before, after)
		}
	}
	want := map[string]any{"root_id": "root-a", "task_id": "t1", "binding_state": "none", "owner": "legacy", "owner_recorded": false,
		"phase": "active", "frozen": false, "generation": float64(0), "unresolved_claims": float64(0), "main_same_generation": false,
		"explicit_pilot": false, "eligible": false, "action_authorization_required": true}
	check(target+"&eligible=true&owner=project", want)
	for _, tc := range []struct {
		method, url string
		code        int
	}{
		{"GET", path, 400},
		{"GET", target + "&user=other", 404},
		{"GET", target + "&root=root-b", 400},
		{"GET", target + "&root_id=root-b", 400},
		{"GET", path + "?root_id=root-b", 404},
		{"GET", path + "?root_id=secret-unknown", 404},
		{"GET", "/api/tasks/missing/project-pilot-preflight?root_id=root-a", 404},
		{"POST", target, 404},
	} {
		before := version()
		rec := doReq(t, h, tc.method, tc.url, "")
		if after := version(); after != before {
			t.Fatalf("rejected request wrote state: data_version %d -> %d", before, after)
		}
		if rec.Code != tc.code || strings.Contains(rec.Body.String(), "secret-unknown") || strings.Contains(rec.Body.String(), "project cutover") {
			t.Fatalf("%s %s status=%d body=%s", tc.method, tc.url, rec.Code, rec.Body)
		}
	}

	ref := projectref.ProjectRef{NodeID: "node-test", RootID: "root-a", RootInstance: "instance-private", ProjectID: "pilot-private", Revision: 1}
	bind := func(key string) kanban.ProjectContext {
		t.Helper()
		b, err := svc.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{RootID: ref.RootID, Ref: ref, ContextKey: key})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	bind(kanban.ProjectMainContextKey)
	binding := bind(kanban.ProjectTaskContextKey("t1"))
	req := kanban.ProjectCutoverRequest{RootID: ref.RootID, TaskID: "t1", Binding: binding}
	state, err := store.ProjectCutover().Freeze(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	req.ExpectedGeneration = state.Generation
	state, err = store.ProjectCutover().SwitchToProject(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	want["binding_state"], want["owner"], want["owner_recorded"] = "bound", "project", true
	want["generation"], want["main_same_generation"] = float64(state.Generation), true
	check(target, want)
	pilot := kanban.ProjectDialogActionPilot{RootID: ref.RootID, TaskID: "t1", ActorID: "operator-private", ProjectID: ref.ProjectID,
		RootInstance: ref.RootInstance, BindingRevision: ref.Revision, CutoverGeneration: state.Generation}
	if err := svc.SetProjectDialogActionPilot(&pilot); err != nil {
		t.Fatal(err)
	}
	want["explicit_pilot"], want["eligible"] = true, true
	want["pilot_expired"], want["pilot_renewable"], want["pilot_expires_at"] = false, false, "0001-01-01T00:00:00Z"
	check(path+"?root=root-a", want)
	pilot.CutoverGeneration++
	if err := svc.SetProjectDialogActionPilot(&pilot); err != nil {
		t.Fatal(err)
	}
	want["eligible"] = false
	check(target, want)
}

func TestPilotMutationRequiresControllerPort(t *testing.T) {
	h := (&HTTPHandler{AppContext: &AppContext{}}).Routes()
	rec := doReq(t, h, "POST", "/api/tasks/t1/project-pilot?root_id=a", "{}")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing control port returned %d", rec.Code)
	}
}
