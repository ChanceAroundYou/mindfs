package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"mindfs/server/internal/actionclass"
	"mindfs/server/internal/api"
	"mindfs/server/internal/api/usecase"
	"mindfs/server/internal/controlsync"
	"mindfs/server/internal/fs"
	"mindfs/server/internal/kanban"
	"mindfs/server/internal/nodeinfo"
	"mindfs/server/internal/session"
)

func TestSessionLinkAfterProjectRegistration(t *testing.T) {
	ctx := t.Context()
	t.Setenv(kanban.TestTaskDBDirEnv, t.TempDir())
	parent := t.TempDir()
	dirs := fs.NewRegistry(filepath.Join(parent, "roots.json"))
	ws := &api.AppContext{Dirs: dirs}
	ws.Kanban = kanban.NewService(ws)
	ws.SetRuntimeContext(usecase.RuntimeContextConfig{NodeName: "主控"}, "acct")
	dir := filepath.Join(parent, "mindfs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := dirs.Upsert(dir)
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := ws.GetSessionManager(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	chat := func() string {
		m, err := mgr.Create(ctx, session.CreateInput{Type: session.TypeChat, Agent: "codex"})
		if err != nil {
			t.Fatal(err)
		}
		return m.Key
	}
	a, b := chat(), chat()
	projects, err := controlsync.NewProjectMapAt(parent)
	if err != nil {
		t.Fatal(err)
	}
	owners, err := controlsync.NewProjectOwnerIndexAt(parent)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(l SessionLink) *api.HTTPHandler {
		h := &api.HTTPHandler{AppContext: ws, NodeID: "home", NodeName: "主控", NodeRole: nodeinfo.RoleController}
		wireLifecycleAuthority(h, sharedServices{projectMap: projects, projectOwnerIndex: owners, sessionLinks: []SessionLink{l}}, ws.Kanban)
		return h
	}
	req := actionclass.Request{
		Actor:  actionclass.ManagedActor{UserID: "acct", NodeID: "主控", RootID: root.ID, SessionKey: a, Resolved: true, Role: actionclass.RoleChat, Source: actionclass.SourceSessionChannel},
		Target: actionclass.Target{NodeID: "主控", RootID: root.ID, SessionKey: b, State: actionclass.TargetActive}, Action: actionclass.ActionSessionSend}
	check := func(h *api.HTTPHandler, q actionclass.Request, want bool) {
		t.Helper()
		d := h.LocalAgentAuthority.Authorize(ctx, q)
		err := h.TargetExecutionRecheck(ctx, q)
		if d.Allowed != want || (err == nil) != want || (want && (len(d.Scopes) != 1 || d.Scopes[0] != "session.send:"+q.Target.SessionKey)) {
			t.Fatalf("want allow=%v, decision=%+v, recheck=%v", want, d, err)
		}
	}
	l := SessionLink{UserID: "acct", FromRoot: root.ID, FromSession: a, ToRoot: root.ID, ToSession: b, ExpiresAt: time.Now().Add(time.Hour)}
	legacy := mk(l)
	check(legacy, req, true)
	ref, err := projects.RegisterRoot(controlsync.RootObservation{NodeID: "home", RootID: root.ID, RootInstance: pilotRootInstance("home", root)})
	if err != nil {
		t.Fatal(err)
	}
	check(legacy, req, true)
	req.Target.ProjectRef = ref
	check(legacy, req, true)
	bad := req
	bad.Target.ProjectRef.Revision++
	check(legacy, bad, false)
	q := req
	q.Target = actionclass.Target{NodeID: "fn-id", RootID: "CMAI", SessionKey: "peer", State: actionclass.TargetActive}
	check(legacy, q, true)
	binding, ok := legacy.OutgoingSessionLink(ctx, q)
	if !ok || binding.From != ref {
		t.Fatal("missing source project identity")
	}
	wrong := q
	wrong.Actor.Role = actionclass.RoleWorker
	wrong.Actor.TaskID = "task"
	if legacy.LocalAgentAuthority.Authorize(ctx, wrong).Allowed {
		t.Error("worker sent over chat link")
	}
	store, err := ws.Kanban.TaskStoreForRoot(root.ID)
	if err != nil {
		t.Fatal(err)
	}
	own := kanban.NewProjectOwnership(store, "home", nil)
	_, err = own.RequestProjectStop(ctx, ref, kanban.ProjectStopRequest{RequestID: "stop", ActionID: "send", TargetNodeID: "home", TargetRootID: root.ID, Reachable: true})
	if err != nil {
		t.Fatal(err)
	}
	check(legacy, req, false)
	check(legacy, q, false)
	if _, err := projects.Unbind("home", root.ID); err != nil {
		t.Fatal(err)
	}
	check(legacy, req, false)
	check(legacy, q, false)
	if _, err := projects.RegisterRoot(controlsync.RootObservation{NodeID: "home", RootID: root.ID, RootInstance: "replacement"}); err != nil {
		t.Fatal(err)
	}
	check(legacy, q, false)
}
