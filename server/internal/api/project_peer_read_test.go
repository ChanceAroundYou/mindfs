package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/agentgw"
	"mindfs/server/internal/controlsync"
)

// Exercise the session channel, both gateways and the one-use controller receipt.
func checkChatPeerRead(t *testing.T, source, target *governanceFixture, ref controlsync.ProjectRef) {
	t.Helper()
	source.handler.ProjectRefs = nil // only the target has its local binding
	defer func() { source.handler.ProjectRefs = projectPeerRefStub{ref: ref} }()
	control := target.handler.AppContext.ProjectPilotControl
	workspace := control.Workspace
	control.Observe = workspace
	control.Workspace = func(context.Context, string) (ProjectWorkspace, error) {
		t.Error("read initialized the workspace")
		return ProjectWorkspace{}, nil
	}
	defer func() { control.Observe = nil; control.Workspace = workspace }()
	original := target.handler.ProjectRefs
	defer func() { target.handler.ProjectRefs = original }()
	target.handler.ProjectRefs = projectPeerRefStub{ref: ref}
	read := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/local/api/agent/"+path, nil)
		r.Host = "127.0.0.1:7433"
		r.RemoteAddr = "127.0.0.1:50000"
		r.Header.Set(localHeaderName, localHeaderValue)
		id := agentgw.CallerIdentity{UserID: "u1", NodeName: "home", RootID: "from", SessionKey: "ordinary", Role: agentgw.RoleChat}
		w := httptest.NewRecorder()
		source.router.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionCallerKey{}, id)))
		return w
	}
	checks := 0

	source.handler.ChatProjectRead = func(_ context.Context, req actionclass.Request) (controlsync.ProjectRef, bool) {
		checks++
		return controlsync.ProjectRef{}, req.Actor.Source == actionclass.SourceSessionChannel && req.Actor.SessionKey == "ordinary" && req.Target.RootID == "root" && req.Target.NodeID == "worker"
	}
	defer func() { source.handler.ChatProjectRead = nil }()
	for path, want := range map[string]string{
		"project?node=worker&root=root":                                      `"ready":true`,
		"tasks?node=worker&root=root&limit=1":                                target.taskID,
		"tasks/" + target.taskID + "?node=worker&root=root":                  `"dispatch"`,
		"tasks/" + target.taskID + "/router-decisions?node=worker&root=root": `"decisions"`,
	} {
		checks = 0
		if rec := read(path); rec.Code != 200 || !strings.Contains(rec.Body.String(), want) || checks != 2 {
			t.Fatalf("%s: %d %s checks=%d", path, rec.Code, rec.Body, checks)
		}
	}
	if got := read("tasks/" + target.taskID + "/runflow/nodes?node=worker&root=root"); got.Code != 404 {
		t.Fatalf("no run: %d %s", got.Code, got.Body)
	}
	for _, path := range []string{"tasks?node=worker&root=root&root_id=other", "tasks?node=worker&root=other", "tasks?node=worker&root=root&node=other"} {
		if rec := read(path); rec.Code < 400 {
			t.Fatalf("invalid read %s: %d", path, rec.Code)
		}
	}
	stale := ref
	stale.Revision++
	target.handler.ProjectRefs = projectPeerRefStub{ref: stale}
	if got := read("tasks?node=worker&root=root"); got.Code != 403 {
		t.Fatalf("stale target returned %d", got.Code)
	}
	target.handler.ProjectRefs = projectPeerRefStub{ref: ref}
	checks = 0
	source.handler.ChatProjectRead = func(context.Context, actionclass.Request) (controlsync.ProjectRef, bool) {
		checks++
		return controlsync.ProjectRef{}, checks == 1
	}
	if got := read("tasks?node=worker&root=root"); got.Code != http.StatusForbidden || checks != 2 {
		t.Fatalf("revoked in transit: %d, checks=%d", got.Code, checks)
	}
}
