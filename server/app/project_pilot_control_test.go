package app

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/api"
	"mindfs/server/internal/kanban"
)

func TestLCProjectPilotOperator(t *testing.T) {
	useLCGrantCapabilityProvider(t)
	f := newLCGrantFixture(t)
	ctx := prmNewCtx(t)
	mgr, ws := prmBuildWorkspace(t, ctx, f.shared)
	root, ref := lcGrantSetupProject(t, f, ctx, ws, "operator")
	svc := ws.Kanban
	store, err := svc.TaskStoreForRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	const task = "pilot-operator"
	if _, err = store.CreateTask(ctx, kanban.Task{ID: task, RootID: root, Status: kanban.StatusPending, WorktreeRootID: root}, kanban.TaskEvent{ID: "pilot-event", TaskID: task, Type: "created"}); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.EnsureProjectContext(ctx, kanban.EnsureProjectContextInput{RootID: root, Ref: ref, ContextKey: kanban.ProjectTaskContextKey(task)}); err != nil {
		t.Fatal(err)
	}
	handler := &api.HTTPHandler{AppContext: ws}
	wireApprovalLedger(ws, handler)
	h := handler.Routes()
	base := "/api/tasks/" + task + "/project-pilot"
	request := func(method, path, body string, want int) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, path+"?root_id="+root, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s %s status=%d want=%d %s", method, path, body, rec.Code, want, rec.Body.String())
		}
		var v map[string]any
		if want == 200 {
			if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
				t.Fatal(err)
			}
		}
		return v
	}
	snap := func() map[string]any { return request("GET", base+"-preflight", "", 200) }
	for _, action := range []string{"issue_read", "freeze", "switch", "register", "revoke", "freeze", "rollback", "revoke_read"} {
		pre := snap()
		if pre["controls_enabled"] != true || pre["binding_token"] == nil {
			t.Fatalf("unavailable %v", pre)
		}
		body := fmt.Sprintf(`{"action":%q,"binding_token":%q,"generation":%v,"read_mandate_generation":%v}`, action, pre["binding_token"], pre["generation"], pre["read_mandate_generation"])
		request("POST", base, body, 204)
		request("POST", base, body, 409)
	}
	if got := snap(); got["owner"] != "legacy" || got["frozen"] != false || got["read_mandate_active"] != false || got["pilot_registered"] != false {
		t.Fatal(got)
	}
	mgr.SetRole("worker")
	if snap()["controls_enabled"] == true {
		t.Fatal("non-controller workspace retained controls")
	}
}
